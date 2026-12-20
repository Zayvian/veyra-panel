package service

import (
	"errors"
	"testing"
	"time"

	"github.com/Zayvian/veyra-panel/internal/store"
)

// A renewal counts from the later of the current expiry and now, turns the
// account back on, optionally zeroes its counter, and is pushed as a user
// change rather than a listener rebuild.
func TestRenewUser(t *testing.T) {
	day := 24 * time.Hour
	// offset places the current expiry relative to now; fromNow says the new
	// expiry counts from now (lapsed) rather than from the old one (early).
	for _, tc := range []struct {
		name    string
		offset  time.Duration
		days    int
		fromNow bool
	}{
		{name: "early renewal adds to what is left", offset: 10 * day, days: 30},
		{name: "lapsed renewal counts from now", offset: -5 * day, days: 30, fromNow: true},
		{name: "expiring this instant counts from now", offset: 0, days: 7, fromNow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := newTestService(t)
			exp := time.Now().Add(tc.offset).Truncate(time.Second)
			u, err := svc.CreateUser(NewUser{Name: "alice", ExpiresAt: &exp})
			if err != nil {
				t.Fatal(err)
			}
			before := time.Now()
			got, err := svc.RenewUser(u.ID, tc.days)
			if err != nil {
				t.Fatal(err)
			}
			after := time.Now()
			if got.ExpiresAt == nil {
				t.Fatal("renewal removed the expiry")
			}
			if tc.fromNow {
				lo := before.Truncate(time.Second).AddDate(0, 0, tc.days)
				hi := after.AddDate(0, 0, tc.days)
				if got.ExpiresAt.Before(lo) || got.ExpiresAt.After(hi) {
					t.Fatalf("expiry %v, want %d days from now", got.ExpiresAt, tc.days)
				}
			} else if want := exp.AddDate(0, 0, tc.days); !got.ExpiresAt.Equal(want) {
				t.Fatalf("expiry %v, want %v", got.ExpiresAt, want)
			}
			if !got.Active(time.Now()) {
				t.Fatal("renewed account is not active")
			}
		})
	}
}

func TestRenewUserReenablesAndResetsTraffic(t *testing.T) {
	svc := newTestService(t)
	past := time.Now().Add(-time.Hour)
	u, err := svc.CreateUser(NewUser{Name: "alice", ExpiresAt: &past, TrafficLimit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := svc.CreateUser(NewUser{Name: "bob", TrafficLimit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	u.Enabled = false
	if err := svc.UpdateUser(u); err != nil {
		t.Fatal(err)
	}
	n, _, err := svc.CreateNode("tokyo", "jp.example.com", "JP")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store().AddTraffic(n.ID, 0, map[int64][2]int64{u.ID: {600, 600}, bob.ID: {10, 10}}); err != nil {
		t.Fatal(err)
	}
	spy := &spyNotifier{}
	svc.SetNotifier(spy)

	// Renewing a lapsed account starts it from zero.
	got, err := svc.RenewUser(u.ID, 30)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled {
		t.Fatal("renewal did not re-enable the account")
	}
	if got.TrafficUsed != 0 || got.TrafficUp != 0 || got.TrafficDown != 0 {
		t.Fatalf("lapsed renewal did not zero the counter: %+v", got)
	}

	// An early renewal leaves the running cycle alone.
	if _, err := svc.Store().AddTraffic(n.ID, 0, map[int64][2]int64{u.ID: {100, 100}}); err != nil {
		t.Fatal(err)
	}
	got, err = svc.RenewUser(u.ID, 30)
	if err != nil {
		t.Fatal(err)
	}
	if got.TrafficUsed == 0 {
		t.Fatal("early renewal zeroed the counter")
	}
	if !got.Active(time.Now()) {
		t.Fatal("renewed account is not active")
	}
	if b, _ := svc.User(bob.ID); b.TrafficUsed == 0 {
		t.Fatal("renewing alice reset bob")
	}
	if spy.users != 2 || len(spy.config) != 0 {
		t.Fatalf("notifications: users=%d config=%v, want two user pushes and no config", spy.users, spy.config)
	}
}

// No expiry is not something a renewal should start enforcing.
func TestRenewUserWithoutExpiryKeepsNone(t *testing.T) {
	svc := newTestService(t)
	u, err := svc.CreateUser(NewUser{Name: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.RenewUser(u.ID, 30)
	if err != nil {
		t.Fatal(err)
	}
	if got.ExpiresAt != nil {
		t.Fatalf("renewal gave an unlimited account an expiry: %v", got.ExpiresAt)
	}
}

func TestRenewUserRejectsBadInput(t *testing.T) {
	svc := newTestService(t)
	u, err := svc.CreateUser(NewUser{Name: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	for _, days := range []int{0, -1, MaxRenewDays + 1} {
		if _, err := svc.RenewUser(u.ID, days); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%d days: %v, want ErrInvalid", days, err)
		}
	}
	if _, err := svc.RenewUser(999, 30); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown user: %v, want ErrNotFound", err)
	}
}

// A lapsed account renewed later starts a fresh month on the renewal day; an
// early renewal keeps the day its expiry still lines up with.
func TestRenewingALapsedAccountMovesTheResetDay(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
		moves  bool
	}{
		{"lapsed", -2 * 24 * time.Hour, true},
		{"early", 10 * 24 * time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := newTestService(t)
			exp := time.Now().Add(tc.offset)
			oldDay := time.Now().AddDate(0, 0, 3).Day()
			u, err := svc.CreateUser(NewUser{Name: "alice", ExpiresAt: &exp, ResetDay: oldDay, ResetHour: 4, ResetMinute: 5})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Store().DB().Exec(`UPDATE users SET traffic_used = 123 WHERE id = ?`, u.ID); err != nil {
				t.Fatal(err)
			}
			got, err := svc.RenewUser(u.ID, 30)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			if tc.moves {
				if got.ResetDay != now.Day() || got.ResetHour != now.Hour() {
					t.Errorf("reset schedule = day %d %02d:%02d, want the renewal moment", got.ResetDay, got.ResetHour, got.ResetMinute)
				}
			} else if got.ResetDay != oldDay || got.ResetHour != 4 || got.ResetMinute != 5 {
				t.Errorf("an early renewal moved the reset schedule to day %d %02d:%02d", got.ResetDay, got.ResetHour, got.ResetMinute)
			}
			// Moving the day must not read as an overdue reset.
			if n, _ := svc.RunDueResets(); n != 0 {
				t.Errorf("the sweep reset %d accounts right after renewal", n)
			}
			// A lapsed renewal starts from zero; an early one keeps the cycle's usage.
			want := int64(123)
			if tc.moves {
				want = 0
			}
			if after, _ := svc.User(u.ID); after.TrafficUsed != want {
				t.Errorf("usage after renewal = %d, want %d", after.TrafficUsed, want)
			}
		})
	}
}

// By months, the renewal is calendar months from the later of the current
// expiry and now: an early renewal lands on the same day of a later month.
func TestRenewUserMonths(t *testing.T) {
	svc := newTestService(t)
	exp := time.Now().Add(20 * 24 * time.Hour).Truncate(time.Second)
	u, err := svc.CreateUser(NewUser{Name: "alice", ExpiresAt: &exp})
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.RenewUserMonths(u.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := store.AddMonths(exp.In(time.Local), 1); !got.ExpiresAt.Equal(want) {
		t.Fatalf("expiry %v, want %v", got.ExpiresAt, want)
	}
	if got.ExpiresAt.Day() != exp.In(time.Local).Day() && exp.In(time.Local).Day() <= 28 {
		t.Fatalf("expiry %v is not on the same day of the month as %v", got.ExpiresAt, exp)
	}

	// Lapsed: from now.
	past := time.Now().Add(-5 * 24 * time.Hour)
	v, err := svc.CreateUser(NewUser{Name: "bob", ExpiresAt: &past})
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now().Truncate(time.Second)
	got, err = svc.RenewUserMonths(v.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	if lo, hi := store.AddMonths(before, 3), store.AddMonths(after, 3); got.ExpiresAt.Before(lo) || got.ExpiresAt.After(hi) {
		t.Fatalf("lapsed expiry %v, want 3 months from now", got.ExpiresAt)
	}

	for _, n := range []int{0, -1, MaxRenewMonths + 1} {
		if _, err := svc.RenewUserMonths(u.ID, n); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%d months: err = %v, want ErrInvalid", n, err)
		}
	}
}

// Ran out of traffic before the plan ended and bought again: the new period
// starts now — expiry from now, reset day moved to now, counter zeroed —
// rather than after the current expiry.
func TestRestartUserStartsTheNewPeriodNow(t *testing.T) {
	svc := newTestService(t)
	exp := time.Now().Add(15 * 24 * time.Hour)
	oldDay := time.Now().AddDate(0, 0, 15).Day()
	u, err := svc.CreateUser(NewUser{Name: "alice", ExpiresAt: &exp, TrafficLimit: 100,
		ResetDay: oldDay, ResetHour: 4, ResetMinute: 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store().DB().Exec(`UPDATE users SET traffic_used = 100 WHERE id = ?`, u.ID); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Truncate(time.Second)
	got, err := svc.RestartUser(u.ID, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	if lo, hi := store.AddMonths(before, 1), store.AddMonths(after, 1); got.ExpiresAt.Before(lo) || got.ExpiresAt.After(hi) {
		t.Errorf("expiry %v, want one month from now", got.ExpiresAt)
	}
	if got.ResetDay != after.Day() || got.ResetHour != after.Hour() {
		t.Errorf("reset schedule = day %d %02d:%02d, want now", got.ResetDay, got.ResetHour, got.ResetMinute)
	}
	if got.TrafficUsed != 0 || !got.Active(time.Now()) {
		t.Errorf("used %d active %v, want 0 and active", got.TrafficUsed, got.Active(time.Now()))
	}
	if n, _ := svc.RunDueResets(); n != 0 {
		t.Errorf("the sweep reset %d accounts right after the restart", n)
	}

	// No expiry: none is added, but the reset day still moves to now.
	v, err := svc.CreateUser(NewUser{Name: "bob", TrafficLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store().DB().Exec(`UPDATE users SET traffic_used = 100 WHERE id = ?`, v.ID); err != nil {
		t.Fatal(err)
	}
	got, err = svc.RestartUser(v.ID, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if got.ExpiresAt != nil || got.TrafficUsed != 0 || got.ResetDay != now.Day() {
		t.Errorf("no-expiry restart: expiry %v used %d reset day %d", got.ExpiresAt, got.TrafficUsed, got.ResetDay)
	}

	for _, md := range [][2]int{{0, 0}, {1, 1}, {-1, 0}, {MaxRenewMonths + 1, 0}, {0, MaxRenewDays + 1}} {
		if _, err := svc.RestartUser(u.ID, md[0], md[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("%v: err = %v, want ErrInvalid", md, err)
		}
	}
}
