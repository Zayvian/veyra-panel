// Package service holds the panel's business logic.
//
// Nothing here knows about HTTP. That is deliberate: the htmx handlers are a
// thin transport on top of these calls, so a later JSON API — for a React UI,
// say — can sit beside them without any of the data model, node protocol,
// subscription or accounting logic moving.
package service

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Zayvian/veyra-panel/internal/store"
)

// Notifier lets the service tell the node hub that something it pushes has
// changed. Split in two because the two have very different costs: a user
// change is hot-swapped on the node, a config change rebuilds listeners and
// drops live connections.
type Notifier interface {
	UsersChanged()
	ConfigChanged(nodeID int64)
}

type nopNotifier struct{}

func (nopNotifier) UsersChanged()       {}
func (nopNotifier) ConfigChanged(int64) {}

type Service struct {
	st     *store.Store
	notify Notifier
	// lastScheduleCheck lets the minute scheduler tell live nodes precisely when
	// an expiry boundary was crossed, without rebuilding every user list every
	// minute.
	scheduleMu        sync.Mutex
	lastScheduleCheck time.Time
	// totpMu serialises second-factor checks, so one code or recovery code
	// cannot be spent by two logins at once.
	totpMu sync.Mutex
}

func New(st *store.Store) *Service {
	return &Service{st: st, notify: nopNotifier{}}
}

// SetNotifier wires the hub in. Done after construction so the hub can hold a
// reference to the service without a circular dependency.
func (s *Service) SetNotifier(n Notifier) { s.notify = n }

func (s *Service) Store() *store.Store { return s.st }

var ErrInvalid = errors.New("invalid")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

func checkName(kind, name string) error {
	runes := []rune(name)
	if len(runes) == 0 || len(runes) > 32 || !isNameLetterOrNumber(runes[0]) {
		return invalid("%s %q must be 1-32 Unicode letters or digits, with optional dot, dash or underscore", kind, name)
	}
	for _, r := range runes[1:] {
		if !isNameLetterOrNumber(r) && r != '.' && r != '-' && r != '_' {
			return invalid("%s %q must be 1-32 Unicode letters or digits, with optional dot, dash or underscore", kind, name)
		}
	}
	return nil
}

func isNameLetterOrNumber(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

// ── users ───────────────────────────────────────────────────────────────────

// NewUser describes a user to create. Credentials are not in it: they are
// generated, never supplied, so there is no path by which a weak one gets in.
type NewUser struct {
	Name         string
	Note         string
	ExpiresAt    *time.Time
	TrafficLimit int64
	IPLimit      int
	ResetDay     int
	ResetHour    int
	ResetMinute  int
}

func (s *Service) CreateUser(nu NewUser) (*store.User, error) {
	nu.Name = strings.TrimSpace(nu.Name)
	if err := checkName("user name", nu.Name); err != nil {
		return nil, err
	}
	if nu.TrafficLimit < 0 {
		return nil, invalid("traffic limit cannot be negative")
	}
	nu.ResetHour, nu.ResetMinute = ClampResetTime(nu.ResetHour, nu.ResetMinute)

	u := &store.User{
		Name:         nu.Name,
		VlessUUID:    NewUUID(),
		Password:     NewPassword(),
		SSPassword:   NewSSPassword(),
		SubToken:     NewSubToken(),
		Enabled:      true,
		ExpiresAt:    nu.ExpiresAt,
		TrafficLimit: nu.TrafficLimit,
		IPLimit:      nu.IPLimit,
		ResetDay:     ClampResetDay(nu.ResetDay),
		ResetHour:    nu.ResetHour,
		ResetMinute:  nu.ResetMinute,
		Note:         nu.Note,
	}
	if err := s.st.CreateUser(u); err != nil {
		return nil, err
	}
	s.notify.UsersChanged()
	return u, nil
}

func (s *Service) Users() ([]*store.User, error) { return s.st.Users() }

func (s *Service) User(id int64) (*store.User, error) { return s.st.User(id) }

// UpdateUser applies an edit. The caller passes the user it read and modified;
// traffic_used is not written, so a stale value in the form cannot reset
// someone's accumulated usage.
func (s *Service) UpdateUser(u *store.User) error {
	u.Name = strings.TrimSpace(u.Name)
	if err := checkName("user name", u.Name); err != nil {
		return err
	}
	if u.TrafficLimit < 0 {
		return invalid("traffic limit cannot be negative")
	}
	u.ResetDay = ClampResetDay(u.ResetDay)
	u.ResetHour, u.ResetMinute = ClampResetTime(u.ResetHour, u.ResetMinute)
	if u.IPLimit < 0 {
		return invalid("address limit cannot be negative")
	}
	prev, err := s.st.User(u.ID)
	if err != nil {
		return err
	}
	if err := s.st.UpdateUser(u); err != nil {
		return err
	}
	// Switching a schedule on starts the cycle now. Otherwise an account that
	// has been running for months would be measured against a boundary in the
	// past, be found overdue, and lose its counter on the next sweep — which is
	// not what "from now on, reset monthly" means to whoever just asked for it.
	//
	// The schedule compared is the effective one, so clearing an expiry or a
	// reset day — which falls back to the creation-date schedule — counts too.
	pd, ph, pm := prev.ResetSchedule()
	nd, nh, nm := u.ResetSchedule()
	if (pd != nd || ph != nh || pm != nm) && nd > 0 {
		if err := s.st.TouchUserReset(u.ID); err != nil {
			return err
		}
	}
	s.notify.UsersChanged()
	return nil
}

func (s *Service) DeleteUser(id int64) error {
	if err := s.st.DeleteUser(id); err != nil {
		return err
	}
	s.notify.UsersChanged()
	return nil
}

// UserIPLimits is the cap on concurrent source addresses for every active user
// this node serves, keyed by the name the node knows them by. Users with no cap
// are omitted, so the common case sends nothing.
//
// Only active users, and only this node's: an expired or over-quota account is
// not in the node's user list at all, and neither is one restricted to other
// nodes. A limit for a name the node has never heard of is noise — and it hands
// every node, rented machines included, the panel's whole customer list.
func (s *Service) UserIPLimits(nodeID int64) (map[string]int, error) {
	onNode, err := s.nodeUserIDs(nodeID)
	if err != nil {
		return nil, err
	}
	users, err := s.st.Users()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := map[string]int{}
	for _, u := range users {
		if _, ok := onNode[u.Name]; !ok {
			continue
		}
		if u.IPLimit > 0 && u.Active(now) {
			out[u.Name] = u.IPLimit
		}
	}
	return out, nil
}

// UserInboundIDs is the set of inbounds this user may use. Empty means every
// inbound — the common case, and the reason the restriction is stored as rows
// that exist rather than as a flag.
func (s *Service) UserInboundIDs(id int64) ([]int64, error) {
	return s.st.UserInboundIDs(id)
}

// SetUserInbounds replaces that set. Passing none removes the restriction
// entirely rather than leaving the user with access to nothing, which is what
// clearing every checkbox in a UI means.
func (s *Service) SetUserInbounds(id int64, inboundIDs []int64) error {
	if _, err := s.st.User(id); err != nil {
		return err
	}
	if err := s.st.SetUserInbounds(id, inboundIDs); err != nil {
		return err
	}
	// The node's user lists are per inbound, so this changes what it must hold
	// even though no user record moved.
	s.notify.UsersChanged()
	return nil
}

func (s *Service) ResetUserTraffic(id int64) error {
	if err := s.st.ResetUserTraffic(id); err != nil {
		return err
	}
	// Resetting usage can bring a user back under their limit, which makes them
	// active again — the node has to hear about it.
	s.notify.UsersChanged()
	return nil
}

// MaxRenewDays bounds one renewal. Ten years is far past any real plan; the
// bound is there so a typo cannot overflow the expiry.
const MaxRenewDays = 3650

// MaxRenewMonths bounds one renewal by months, ten years like MaxRenewDays.
const MaxRenewMonths = 120

// RenewUser is what a payment turns into: the account extended by days from
// its current expiry or now, whichever is later, and switched back on; a lapsed
// account also starts from zero used traffic. See store.RenewUser for the details.
func (s *Service) RenewUser(id int64, days int) (*store.User, error) {
	if days < 1 || days > MaxRenewDays {
		return nil, invalid("renewal must be between 1 and %d days", MaxRenewDays)
	}
	return s.renew(id, 0, days)
}

// RenewUserMonths is RenewUser by calendar months: 12-04 plus one month is
// 01-04, however long December is. A month-end date the target month does not
// have lands on its last day.
func (s *Service) RenewUserMonths(id int64, months int) (*store.User, error) {
	if months < 1 || months > MaxRenewMonths {
		return nil, invalid("renewal must be between 1 and %d months", MaxRenewMonths)
	}
	return s.renew(id, months, 0)
}

// RestartUser is a renewal for a customer who ran out of traffic before the
// plan ended and bought again: the new period — expiry, reset day and a zeroed
// counter — starts now instead of after the current expiry. One of months and
// days is set, bounded like the renewals above.
func (s *Service) RestartUser(id int64, months, days int) (*store.User, error) {
	if months < 0 || months > MaxRenewMonths || days < 0 || days > MaxRenewDays || (months == 0) == (days == 0) {
		return nil, invalid("renewal must be between 1 and %d months or %d days", MaxRenewMonths, MaxRenewDays)
	}
	return s.renewAt(id, months, days, true)
}

func (s *Service) renew(id int64, months, days int) (*store.User, error) {
	return s.renewAt(id, months, days, false)
}

func (s *Service) renewAt(id int64, months, days int, restart bool) (*store.User, error) {
	if err := s.st.RenewUser(id, months, days, time.Now(), restart); err != nil {
		return nil, err
	}
	// Renewing can bring an expired, disabled or exhausted account back, and the
	// node only serves users it has been told are active.
	s.notify.UsersChanged()
	return s.st.User(id)
}

// ── nodes ───────────────────────────────────────────────────────────────────

// CreateNode returns the node and its join token. The token is shown once and
// only its hash is stored, so this return value is the only chance to record it.
func (s *Service) CreateNode(name, address, country string, rate ...int64) (*store.Node, string, error) {
	rateMilli := int64(1000)
	if len(rate) > 0 {
		rateMilli = rate[0]
	}
	if err := checkRate(rateMilli); err != nil {
		return nil, "", err
	}
	name = strings.TrimSpace(name)
	address = strings.TrimSpace(address)
	if err := checkDisplayName("node name", name); err != nil {
		return nil, "", err
	}
	if address == "" {
		return nil, "", invalid("node address is required")
	}
	country = strings.ToUpper(strings.TrimSpace(country))
	if country == "" {
		country = "XX"
	}
	if len(country) != 2 {
		return nil, "", invalid("country must be a two-letter code")
	}

	token := NewNodeToken()
	hash, err := HashSecret(token)
	if err != nil {
		return nil, "", err
	}
	n := &store.Node{Name: name, TokenHash: hash, TokenSHA: TokenSHA(token), JoinToken: token,
		Address: address, Country: country, Enabled: true}
	if err := s.st.CreateNode(n, rateMilli); err != nil {
		return nil, "", err
	}
	return n, token, nil
}

func (s *Service) Nodes() ([]*store.Node, error) { return s.st.Nodes() }

func (s *Service) Node(id int64) (*store.Node, error) { return s.st.Node(id) }

func (s *Service) UpdateNode(n *store.Node) error {
	if err := checkSortOrder(n.SortOrder); err != nil {
		return err
	}
	if err := checkRate(n.RateMilli); err != nil {
		return err
	}
	n.StatsResetDay = ClampResetDay(n.StatsResetDay)
	n.StatsResetHour, n.StatsResetMinute = ClampResetTime(n.StatsResetHour, n.StatsResetMinute)
	n.Name = strings.TrimSpace(n.Name)
	if err := checkDisplayName("node name", n.Name); err != nil {
		return err
	}
	if strings.TrimSpace(n.Address) == "" {
		return invalid("node address is required")
	}
	if err := checkOutboundIP(n.OutboundIP); err != nil {
		return err
	}
	// Whether this edit turns the node off decides whether the node has to be
	// told. Renaming one must not: pushing a config rebuilds every listener and
	// drops every live connection, which is a strange price for fixing a typo.
	prev, err := s.st.Node(n.ID)
	if err != nil {
		return err
	}
	if err := s.st.UpdateNode(n); err != nil {
		return err
	}
	if prev.StatsResetDay != n.StatsResetDay || prev.StatsResetHour != n.StatsResetHour || prev.StatsResetMinute != n.StatsResetMinute {
		// Changing a node's reporting cycle begins a new one now. Otherwise a
		// value from an unrelated old cycle would be presented as this month.
		if n.StatsResetDay > 0 {
			if err := s.st.ResetNodeStats(n.ID); err != nil {
				return err
			}
		}
	}

	// Tags follow the node name, so "ss-tokyo" does not outlive a node called
	// tokyo. That rewrites the config the node runs, so it has to be pushed —
	// and the user lists keyed by those tags go with it.
	renamed := 0
	if prev.Name != n.Name {
		renamed, err = s.retagNodeInbounds(n.ID, n.Name)
		if err != nil {
			return err
		}
	}
	if prev.Enabled != n.Enabled || renamed > 0 || prev.OutboundIP != n.OutboundIP {
		s.notify.ConfigChanged(n.ID)
	}
	// Everything here can move a listener on some *other* node. A relay forwards
	// to this node's address, its tag is derived from the inbound tags a rename
	// rewrites, and it must not stay open once this node is disabled. None of
	// those nodes are mentioned by this edit, so nothing else would tell them.
	if prev.Enabled != n.Enabled || renamed > 0 || prev.Address != n.Address {
		if err := s.notifyRelayHostsOf(n.ID); err != nil {
			return err
		}
	}
	// The address is also what subscriptions point at, so an edit changes
	// generated configs; the node's own running config is otherwise unaffected.
	return nil
}

func (s *Service) RotateNodeToken(id int64) (string, error) {
	token := NewNodeToken()
	hash, err := HashSecret(token)
	if err != nil {
		return "", err
	}
	if err := s.st.RotateNodeToken(id, hash, TokenSHA(token), token); err != nil {
		return "", err
	}
	return token, nil
}

// NodeJoinToken returns the node's join token, or "" if the panel never
// stored it (a node created or last rotated before it did).
func (s *Service) NodeJoinToken(id int64) (string, error) { return s.st.NodeJoinToken(id) }

// DeleteNode refuses while other nodes' inbounds are relayed through this one.
//
// The database would allow a cascade or a null-out; both are worse. Dropping
// the relay silently returns those inbounds to advertising their own node's
// address — exactly the thing the operator set the relay up to avoid, done
// without saying so. Naming them costs one message and leaves the decision
// where it belongs.
func (s *Service) DeleteNode(id int64) error {
	carried, err := s.st.InboundsRelayedVia(id)
	if err != nil {
		return err
	}
	if len(carried) > 0 {
		tags := make([]string, 0, len(carried))
		for _, in := range carried {
			tags = append(tags, in.Tag)
		}
		return invalid("this node relays for %s; change those inbounds first, "+
			"or they would fall back to advertising their own node's address",
			strings.Join(tags, ", "))
	}
	// Inbounds on this node go with it, and each one may have a listener
	// somewhere else. Collected before the delete, because afterwards there is
	// nothing left to ask.
	hosts, err := s.st.NodeInbounds(id)
	if err != nil {
		return err
	}
	if err := s.st.DeleteNode(id); err != nil {
		return err
	}
	seen := map[int64]bool{}
	for _, in := range hosts {
		if in.RelayNodeID != 0 && !seen[in.RelayNodeID] {
			seen[in.RelayNodeID] = true
			s.notify.ConfigChanged(in.RelayNodeID)
		}
	}
	return nil
}

// ── inbounds ────────────────────────────────────────────────────────────────

func (s *Service) CreateInbound(nodeID int64, spec InboundSpec) (*store.Inbound, error) {
	node, err := s.st.Node(nodeID)
	if err != nil {
		return nil, err
	}

	// Tags are globally unique because they address an inbound in the config
	// pushed to a node, so leaving them to be typed by hand is a collision
	// waiting to happen. The panel already knows the node and the protocol,
	// which is exactly what makes a tag unique, so derive it by default and
	// keep the field as an override rather than a requirement.
	spec.Tag = strings.TrimSpace(spec.Tag)
	if spec.Tag == "" {
		slug := spec.Protocol
		if spec.Transport == TransportXHTTP {
			slug = TransportXHTTP
		}
		spec.Tag = s.deriveInboundTag(slug, node.Name)
	}
	if err := checkDisplayName("inbound tag", spec.Tag); err != nil {
		return nil, err
	}
	// Reserved for the listener a relay node runs on another node's behalf.
	// Derived tags always start with a protocol slug so they cannot collide;
	// only a hand-typed one can, and it would silently shadow a relay.
	if strings.HasPrefix(spec.Tag, RelayTagPrefix) {
		return nil, invalid("inbound tag cannot start with %q; that prefix names "+
			"relay listeners", RelayTagPrefix)
	}
	if strings.HasPrefix(spec.Tag, ReservedTagPrefix) {
		return nil, invalid("inbound tag cannot start with %q; the panel names "+
			"its own listeners with it", ReservedTagPrefix)
	}

	in, err := BuildInbound(spec)
	if err != nil {
		return nil, err
	}
	in.NodeID = nodeID
	// Not part of BuildInbound: neither of these changes what the node is sent,
	// only what subscriptions point at — and in the relay case, what a
	// *different* node is sent.
	relay, err := s.resolveRelay(nodeID, spec.RelayNodeID, spec.Port, spec.RelayPort,
		spec.Address, 0)
	if err != nil {
		return nil, err
	}
	in.Address, in.RelayNodeID, in.RelayPort = relay.address, relay.nodeID, relay.port
	if spec.PublicPort < 0 || spec.PublicPort > 65535 {
		return nil, invalid("external port %d out of range", spec.PublicPort)
	}
	in.PublicPort = spec.PublicPort

	if err := s.checkHopConflicts(in); err != nil {
		return nil, err
	}
	if err := s.st.CreateInbound(in); err != nil {
		return nil, err
	}
	s.notify.ConfigChanged(nodeID)
	s.notifyRelayHost(in.RelayNodeID)
	return in, nil
}

// relaySettings is the resolved answer to "what do clients dial for this
// inbound": an external host, a node this panel manages, or neither.
type relaySettings struct {
	address string
	nodeID  int64
	port    int
}

// resolveRelay validates the two mutually exclusive ways of putting an inbound
// somewhere other than its own node, and normalises the unused one to zero.
//
// Keeping both fields populated would leave the subscription generator and the
// relay node's configuration each reading a different one, and an inbound that
// resolves to two addresses is a bug report nobody can reproduce.
func (s *Service) resolveRelay(originNodeID, relayNodeID int64, port, relayPort int,
	address string, exceptID int64,
) (relaySettings, error) {
	address = strings.TrimSpace(address)
	if relayNodeID == 0 {
		if err := CheckRelayAddress(address); err != nil {
			return relaySettings{}, err
		}
		return relaySettings{address: address}, nil
	}
	if address != "" {
		return relaySettings{}, invalid(
			"an inbound relayed through a node cannot also have a connect address")
	}
	if err := s.checkRelay(originNodeID, relayNodeID, port, relayPort, exceptID); err != nil {
		return relaySettings{}, err
	}
	return relaySettings{nodeID: relayNodeID, port: relayPort}, nil
}

// deriveInboundTag builds "<protocol>-<node>", falling back to a numeric suffix
// when a node already has an inbound of that protocol. Sanitising the node name
// matters because it is free-form: "Tokyo #2" has to become something a tag
// accepts, and two nodes that sanitise to the same string still get distinct
// tags from the suffix loop.
func (s *Service) deriveInboundTag(protocol, nodeName string) string {
	base := protoSlug(protocol) + "-" + nodeSlug(nodeName)
	candidate := base
	for i := 2; ; i++ {
		if _, err := s.st.InboundByTag(candidate); errors.Is(err, store.ErrNotFound) {
			return candidate
		} else if err != nil {
			// A lookup failure is not worth failing creation over: hand back
			// the candidate and let the unique index be the real arbiter.
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d", base, i)
	}
}

func (s *Service) Inbounds() ([]*store.Inbound, error) { return s.st.Inbounds() }

func (s *Service) NodeInbounds(nodeID int64) ([]*store.Inbound, error) {
	return s.st.NodeInbounds(nodeID)
}

func (s *Service) SetInboundEnabled(id int64, enabled bool) error {
	in, err := s.st.Inbound(id)
	if err != nil {
		return err
	}
	in.Enabled = enabled
	if err := s.st.UpdateInbound(in); err != nil {
		return err
	}
	s.notify.ConfigChanged(in.NodeID)
	// A relay for a disabled inbound would be an open port answering with a
	// connection refused, so the listener goes with it either way.
	s.notifyRelayHost(in.RelayNodeID)
	return nil
}

func (s *Service) DeleteInbound(id int64) error {
	in, err := s.st.Inbound(id)
	if err != nil {
		return err
	}
	if err := s.st.DeleteInbound(id); err != nil {
		return err
	}
	s.notify.ConfigChanged(in.NodeID)
	s.notifyRelayHost(in.RelayNodeID)
	return nil
}
