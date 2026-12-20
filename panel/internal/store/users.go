package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var ErrNotFound = errors.New("not found")

const userCols = `id, name, vless_uuid, password, ss_password, sub_token,
	enabled, expires_at, traffic_limit, traffic_used, ip_limit,
	reset_day, reset_hour, reset_minute, last_reset_at, note, created_at, traffic_up, traffic_down`

func scanUser(sc interface{ Scan(...any) error }) (*User, error) {
	var u User
	var expires, lastReset sql.NullInt64
	var created int64
	if err := sc.Scan(&u.ID, &u.Name, &u.VlessUUID, &u.Password, &u.SSPassword,
		&u.SubToken, &u.Enabled, &expires, &u.TrafficLimit, &u.TrafficUsed,
		&u.IPLimit, &u.ResetDay, &u.ResetHour, &u.ResetMinute, &lastReset, &u.Note, &created, &u.TrafficUp, &u.TrafficDown); err != nil {
		return nil, err
	}
	if expires.Valid {
		t := time.Unix(expires.Int64, 0).UTC()
		u.ExpiresAt = &t
	}
	if lastReset.Valid {
		t := time.Unix(lastReset.Int64, 0).UTC()
		u.LastResetAt = &t
	}
	u.CreatedAt = time.Unix(created, 0).UTC()
	return &u, nil
}

func (s *Store) CreateUser(u *User) error {
	var expires any
	if u.ExpiresAt != nil {
		expires = u.ExpiresAt.Unix()
	}
	// last_reset_at starts at the creation time, so someone signed up on the
	// 20th with a reset day of the 21st is not reset the very next morning for
	// a month they never had.
	res, err := s.db.Exec(`INSERT INTO users
		(name, vless_uuid, password, ss_password, sub_token, enabled,
		 expires_at, traffic_limit, traffic_used, ip_limit,
		 reset_day, reset_hour, reset_minute, last_reset_at, note, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, unixepoch(), ?, unixepoch())`,
		u.Name, u.VlessUUID, u.Password, u.SSPassword, u.SubToken, u.Enabled,
		expires, u.TrafficLimit, u.IPLimit, u.ResetDay, u.ResetHour, u.ResetMinute, u.Note)
	if err != nil {
		return asConflict(fmt.Errorf("create user %q: %w", u.Name, err))
	}
	u.ID, _ = res.LastInsertId()
	u.CreatedAt = time.Now().UTC()
	return nil
}

func (s *Store) User(id int64) (*User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) UserBySubToken(token string) (*User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE sub_token = ?`, token))
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) Users() ([]*User, error) {
	rows, err := s.db.Query(`SELECT ` + userCols + ` FROM users ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UpdateUser writes the mutable fields. traffic_used is deliberately not among
// them: it is owned by the traffic reporting path and must never be clobbered
// by an edit made in the UI.
func (s *Store) UpdateUser(u *User) error {
	var expires any
	if u.ExpiresAt != nil {
		expires = u.ExpiresAt.Unix()
	}
	// last_reset_at is not written here for the same reason traffic_used is
	// not: the form carries whatever was read when it was opened, and writing
	// that back would move the schedule by however long the form was left open.
	res, err := s.db.Exec(`UPDATE users SET
		name = ?, vless_uuid = ?, password = ?, ss_password = ?,
		enabled = ?, expires_at = ?, traffic_limit = ?, ip_limit = ?,
		reset_day = ?, reset_hour = ?, reset_minute = ?, note = ?
		WHERE id = ?`,
		u.Name, u.VlessUUID, u.Password, u.SSPassword,
		u.Enabled, expires, u.TrafficLimit, u.IPLimit, u.ResetDay, u.ResetHour, u.ResetMinute, u.Note, u.ID)
	if err != nil {
		return asConflict(fmt.Errorf("update user %d: %w", u.ID, err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// UserCredentials is the complete set of client-facing credentials for one
// account. The subscription token is deliberately absent: a subscription
// refresh changes the configs it returns, never the URL a user has saved.
type UserCredentials struct {
	ID         int64
	VlessUUID  string
	Password   string
	SSPassword string
}

// RotateAllUserCredentials replaces every user's connection credentials and
// records the operation in the same transaction. A partial rotation would be
// the worst possible failure mode: some people would need a refresh while
// others could keep using an old leaked configuration.
func (s *Store) RotateAllUserCredentials(credentials []UserCredentials, audit map[string]string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, c := range credentials {
		res, err := tx.Exec(`UPDATE users SET vless_uuid = ?, password = ?, ss_password = ? WHERE id = ?`,
			c.VlessUUID, c.Password, c.SSPassword, c.ID)
		if err != nil {
			return fmt.Errorf("rotate credentials for user %d: %w", c.ID, err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
	}
	for key, value := range audit {
		if _, err := tx.Exec(`INSERT INTO settings (k, v) VALUES (?, ?)
			ON CONFLICT(k) DO UPDATE SET v = excluded.v`, key, value); err != nil {
			return fmt.Errorf("record credential rotation: %w", err)
		}
	}
	return tx.Commit()
}

// ReissueUser replaces one user's subscription token and connection
// credentials together, in one statement. Either alone leaves the account
// open to whoever it was being reissued against: a new URL with the old
// credentials still lets every client that already imported them connect, and
// new credentials behind the old URL hand them straight back on the next
// refresh.
func (s *Store) ReissueUser(c UserCredentials, subToken string) error {
	res, err := s.db.Exec(`UPDATE users SET vless_uuid = ?, password = ?, ss_password = ?, sub_token = ?
		WHERE id = ?`, c.VlessUUID, c.Password, c.SSPassword, subToken, c.ID)
	if err != nil {
		return asConflict(fmt.Errorf("reissue user %d: %w", c.ID, err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RenewUser extends one account by a number of calendar months and days and
// turns it back on, in one transaction, so a renewal can never land
// half-applied.
//
// A month is a calendar month: 12-04 plus one is 01-04, whatever the lengths
// of the months between. A date the target month does not have lands on its
// last day — 01-31 plus one is 02-28 — rather than spilling into the month
// after, as time.AddDate would. The months are added first, then the days.
//
// The period counts from whichever is later, the current expiry or now: renewing
// early adds to what is left, and renewing a lapsed account does not hand back
// the days it spent expired. An account with no expiry keeps none — a renewal
// is not the place to start limiting it.
//
// Used traffic is zeroed only when the account had lapsed: that is a new
// period, and the expiry sweep has normally zeroed it already, so this only
// makes sure. An early renewal leaves the counter alone — the current cycle
// runs on, and the reset schedule clears it when it ends. An account with no
// expiry never lapses, so a renewal never zeroes it either; the 清零 button
// is there for anything else.
//
// Renewing a lapsed account also moves its monthly reset day to the renewal
// moment, because that is where the new period starts: the new expiry counts
// from now, and keeping the old day would make the first month short. An early
// renewal keeps the old day, since its expiry still lines up with it.
//
// restart is for a customer who used up the allowance before the plan ran out
// and bought again: the new period starts now, as if the account had lapsed.
// The expiry counts from now (what was left of the old period goes with the
// traffic it used), used traffic is zeroed and the reset day moves to now. An
// account with no expiry keeps none; its reset day moves all the same, with
// the creation-day schedule it may have been following written down as now.
func (s *Store) RenewUser(id int64, months, days int, now time.Time, restart bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var expires sql.NullInt64
	var resetDay int
	if err := tx.QueryRow(`SELECT expires_at, reset_day FROM users WHERE id = ?`, id).Scan(&expires, &resetDay); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return err
	}
	var next any
	lapsed := restart
	if expires.Valid {
		from := time.Unix(expires.Int64, 0)
		if restart || from.Before(now) {
			from = now
			lapsed = true
		}
		// In local time, so a day is a calendar day and the time of day
		// the account expires at stays where it was.
		next = AddMonths(from.In(time.Local), months).AddDate(0, 0, days).Unix()
	}
	if _, err := tx.Exec(`UPDATE users SET expires_at = ?, enabled = 1 WHERE id = ?`, next, id); err != nil {
		return fmt.Errorf("renew user %d: %w", id, err)
	}
	// With no expiry and no reset day the account follows its creation day;
	// a restart pins that schedule to now instead.
	if lapsed && (resetDay > 0 || (restart && !expires.Valid)) {
		// Stamping last_reset_at starts the cycle now without zeroing anything,
		// as switching any schedule does; otherwise the new day, being today,
		// would read as already overdue.
		local := now.In(time.Local)
		if _, err := tx.Exec(`UPDATE users SET reset_day = ?, reset_hour = ?, reset_minute = ?,
			last_reset_at = ? WHERE id = ?`,
			local.Day(), local.Hour(), local.Minute(), now.Unix(), id); err != nil {
			return fmt.Errorf("renew user %d: %w", id, err)
		}
	}
	if lapsed {
		if _, err := tx.Exec(`UPDATE users SET traffic_used = 0, traffic_up = 0, traffic_down = 0,
			traffic_up_remainder = 0, traffic_down_remainder = 0, last_reset_at = ? WHERE id = ?`,
			now.Unix(), id); err != nil {
			return fmt.Errorf("renew user %d: %w", id, err)
		}
	}
	return tx.Commit()
}

// AddMonths adds calendar months to t, keeping its time of day. A day of the
// month the target month does not have becomes that month's last day.
func AddMonths(t time.Time, months int) time.Time {
	if months == 0 {
		return t
	}
	y, m, d := t.Date()
	first := time.Date(y, m+time.Month(months), 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	last := first.AddDate(0, 1, -1).Day()
	if d > last {
		d = last
	}
	return first.AddDate(0, 0, d-1)
}

func (s *Store) DeleteUser(id int64) error {
	res, err := s.db.Exec(`DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ResetUserTraffic zeroes the counter and stamps the schedule.
//
// The stamp goes on a manual reset too: an operator who has just zeroed someone
// by hand does not want the scheduler doing it again an hour later, and the
// stamp is what says "this cycle is already done".
func (s *Store) ResetUserTraffic(id int64) error {
	_, err := s.db.Exec(
		`UPDATE users SET traffic_used = 0, traffic_up = 0, traffic_down = 0, traffic_up_remainder = 0, traffic_down_remainder = 0, last_reset_at = unixepoch() WHERE id = ?`, id)
	return err
}

// TouchUserReset starts the cycle now without zeroing anything.
//
// Switching a schedule on must not retroactively wipe usage. Without this, an
// account created in January and given a reset day today would be measured
// against a cycle boundary months in the past, be found overdue, and lose its
// counter the moment the sweep next ran — which is not what "from now on, reset
// monthly" means to the person who just asked for it.
func (s *Store) TouchUserReset(id int64) error {
	_, err := s.db.Exec(`UPDATE users SET last_reset_at = unixepoch() WHERE id = ?`, id)
	return err
}

// UserInboundIDs returns the inbounds a user is restricted to. An empty result
// means unrestricted — see the user_inbounds comment in the schema.
func (s *Store) UserInboundIDs(userID int64) ([]int64, error) {
	rows, err := s.db.Query(`SELECT inbound_id FROM user_inbounds WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// UserInboundMap returns every restriction in one query, keyed by user. A user
// absent from the map is unrestricted. Building the push for a node touches
// every user, so doing this per user would be an N+1 on the hot path.
func (s *Store) UserInboundMap() (map[int64]map[int64]bool, error) {
	rows, err := s.db.Query(`SELECT user_id, inbound_id FROM user_inbounds`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[int64]map[int64]bool{}
	for rows.Next() {
		var userID, inboundID int64
		if err := rows.Scan(&userID, &inboundID); err != nil {
			return nil, err
		}
		if out[userID] == nil {
			out[userID] = map[int64]bool{}
		}
		out[userID][inboundID] = true
	}
	return out, rows.Err()
}

func (s *Store) SetUserInbounds(userID int64, inboundIDs []int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM user_inbounds WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, id := range inboundIDs {
		if _, err := tx.Exec(
			`INSERT INTO user_inbounds (user_id, inbound_id) VALUES (?, ?)`, userID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
