package store

import (
	"database/sql"
	"fmt"
	"time"
)

const nodeCols = `id, name, token_hash, token_sha, address, country, enabled,
	last_seen_at, version, created_at, rate_milli, sort_order,
	stats_reset_day, stats_reset_hour, stats_reset_minute, stats_up, stats_down, stats_last_reset_at, outbound_ip`

func scanNode(sc interface{ Scan(...any) error }) (*Node, error) {
	var n Node
	var lastSeen, statsLastReset sql.NullInt64
	var tokenSHA sql.NullString
	var created int64
	if err := sc.Scan(&n.ID, &n.Name, &n.TokenHash, &tokenSHA, &n.Address, &n.Country,
		&n.Enabled, &lastSeen, &n.Version, &created, &n.RateMilli, &n.SortOrder,
		&n.StatsResetDay, &n.StatsResetHour, &n.StatsResetMinute, &n.StatsUp, &n.StatsDown, &statsLastReset, &n.OutboundIP); err != nil {
		return nil, err
	}
	n.TokenSHA = tokenSHA.String
	if lastSeen.Valid {
		t := time.Unix(lastSeen.Int64, 0).UTC()
		n.LastSeenAt = &t
	}
	if statsLastReset.Valid {
		t := time.Unix(statsLastReset.Int64, 0).UTC()
		n.StatsLastResetAt = &t
	}
	n.CreatedAt = time.Unix(created, 0).UTC()
	return &n, nil
}

// CreateNode defaults to 1x unless a rate in thousandths is supplied.
func (s *Store) CreateNode(n *Node, rate ...int64) error {
	n.RateMilli = 1000
	if len(rate) > 0 {
		n.RateMilli = rate[0]
	}
	res, err := s.db.Exec(`INSERT INTO nodes
		(name, token_hash, token_sha, join_token, address, country, enabled, version, created_at, rate_milli)
		VALUES (?, ?, ?, ?, ?, ?, ?, '', unixepoch(), ?)`,
		n.Name, n.TokenHash, nullString(n.TokenSHA), n.JoinToken, n.Address, n.Country, n.Enabled, n.RateMilli)
	if err != nil {
		return asConflict(fmt.Errorf("create node %q: %w", n.Name, err))
	}
	n.ID, _ = res.LastInsertId()
	n.CreatedAt = time.Now().UTC()
	return nil
}

func (s *Store) Node(id int64) (*Node, error) {
	n, err := scanNode(s.db.QueryRow(`SELECT `+nodeCols+` FROM nodes WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return n, err
}

func (s *Store) Nodes() ([]*Node, error) {
	rows, err := s.db.Query(`SELECT ` + nodeCols + ` FROM nodes ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// EnabledNodes is what the subscription generator iterates: a disabled node
// must not appear in anyone's subscription.
func (s *Store) EnabledNodes() ([]*Node, error) {
	rows, err := s.db.Query(`SELECT ` + nodeCols + ` FROM nodes WHERE enabled = 1 ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) UpdateNode(n *Node) error {
	res, err := s.db.Exec(`UPDATE nodes SET
		name = ?, address = ?, country = ?, enabled = ?, rate_milli = ?, sort_order = ?,
		stats_reset_day = ?, stats_reset_hour = ?, stats_reset_minute = ?, outbound_ip = ?
		WHERE id = ?`,
		n.Name, n.Address, n.Country, n.Enabled, n.RateMilli, n.SortOrder,
		n.StatsResetDay, n.StatsResetHour, n.StatsResetMinute, n.OutboundIP, n.ID)
	if err != nil {
		return asConflict(fmt.Errorf("update node %d: %w", n.ID, err))
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return ErrNotFound
	}
	return nil
}

// ResetNodeStats starts a new dashboard reporting period. It deliberately
// leaves the traffic ledger alone: historical node totals must remain auditable.
func (s *Store) ResetNodeStats(id int64) error {
	_, err := s.db.Exec(`UPDATE nodes SET stats_up = 0, stats_down = 0,
		stats_last_reset_at = unixepoch() WHERE id = ?`, id)
	return err
}

// TouchNodeStats starts a monthly schedule without erasing accumulated bytes.
// This is used only for an old row whose operator enabled a schedule through a
// migration or another administrative tool.
func (s *Store) TouchNodeStats(id int64) error {
	_, err := s.db.Exec(`UPDATE nodes SET stats_last_reset_at = unixepoch() WHERE id = ?`, id)
	return err
}

// RotateNodeToken replaces the node's token: its hashes and the plain copy
// the Nodes page shows on request.
func (s *Store) RotateNodeToken(id int64, tokenHash, tokenSHA, joinToken string) error {
	res, err := s.db.Exec(`UPDATE nodes SET token_hash = ?, token_sha = ?, join_token = ? WHERE id = ?`,
		tokenHash, nullString(tokenSHA), joinToken, id)
	if err != nil {
		return err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return ErrNotFound
	}
	return nil
}

// NodeJoinToken returns the node's join token, or "" for a node whose token
// was minted before the panel kept it. It is read on its own rather than with
// the other columns so that it is not in every Node the panel passes around.
func (s *Store) NodeJoinToken(id int64) (string, error) {
	var token string
	err := s.db.QueryRow(`SELECT join_token FROM nodes WHERE id = ?`, id).Scan(&token)
	if err == sql.ErrNoRows {
		return "", ErrNotFound
	}
	return token, err
}

func (s *Store) DeleteNode(id int64) error {
	res, err := s.db.Exec(`DELETE FROM nodes WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return ErrNotFound
	}
	return nil
}

// NodeByTokenSHA is the indexed path for authenticating a node: one lookup,
// rather than a bcrypt against every row. A token no node holds costs a single
// index probe — which is the whole point, because that endpoint is reachable
// without any credential at all.
func (s *Store) NodeByTokenSHA(sha string) (*Node, error) {
	if sha == "" {
		return nil, ErrNotFound
	}
	n, err := scanNode(s.db.QueryRow(
		`SELECT `+nodeCols+` FROM nodes WHERE token_sha = ?`, sha))
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return n, err
}

// SetNodeTokenSHA fills in the lookup key for a node that predates it, the
// first time that node authenticates. Until then its token exists only as a
// bcrypt hash, and a hash cannot be turned back into an index.
func (s *Store) SetNodeTokenSHA(id int64, sha string) error {
	_, err := s.db.Exec(
		`UPDATE nodes SET token_sha = ? WHERE id = ? AND token_sha IS NULL`, sha, id)
	return err
}

// NodesMissingTokenSHA counts the enabled nodes that still need the slow path.
// Once it reaches zero the scan is unreachable for every request, which is what
// closes the hole rather than merely narrowing it.
func (s *Store) NodesMissingTokenSHA() (int, error) {
	var n int
	err := s.db.QueryRow(
		`SELECT count(*) FROM nodes WHERE enabled = 1 AND token_sha IS NULL`).Scan(&n)
	return n, err
}

// nullString keeps empty strings out of a UNIQUE index, where every one of them
// would collide with the next.
func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// MarkNodeSeen records a successful control-channel handshake.
func (s *Store) MarkNodeSeen(id int64, version string) error {
	_, err := s.db.Exec(
		`UPDATE nodes SET last_seen_at = unixepoch(), version = ? WHERE id = ?`, version, id)
	return err
}
