package store

import (
	"strconv"
	"time"
)

// Protocol values stored in inbounds.protocol. They match sing-box's own
// inbound type names, because the config column is sing-box JSON.
const (
	ProtoHysteria2   = "hysteria2"
	ProtoTUIC        = "tuic"
	ProtoVLESS       = "vless"
	ProtoAnyTLS      = "anytls"
	ProtoShadowsocks = "shadowsocks"
)

// CoreXray in inbounds.core runs the inbound in Xray beside sing-box on its
// node. The empty string is sing-box.
const CoreXray = "xray"

type User struct {
	ID   int64
	Name string

	// One credential per protocol. All three are handed to every inbound the
	// user is allowed on; which one matters depends on the protocol.
	VlessUUID  string // VLESS
	Password   string // AnyTLS, plain
	SSPassword string // Shadowsocks 2022 user PSK, base64 of 32 bytes

	SubToken     string
	Enabled      bool
	ExpiresAt    *time.Time // nil = never expires
	TrafficLimit int64      // bytes, 0 = unlimited
	TrafficUsed  int64
	TrafficUp    int64 // billed bytes in the current quota period
	TrafficDown  int64

	// IPLimit caps how many distinct source addresses this user may have
	// connected at once, per node. Zero is no limit.
	//
	// It exists because a subscription is a file: nothing stops the person it
	// was issued to from posting it, and without a cap one account becomes
	// fifty on the same bandwidth bill. Enforced on the node, which is the only
	// place that sees a connection as it is made.
	IPLimit int

	// ResetDay is the day of the month TrafficUsed goes back to zero, for a
	// monthly allowance rather than a lifetime one. Zero is never. A day past
	// the end of a short month clamps to that month's last day, so 31 means
	// "the last day of every month" and February is not skipped.
	ResetDay int
	// ResetHour and ResetMinute are local server time. Existing schedules
	// migrate as 00:00, which is the original behaviour.
	ResetHour   int
	ResetMinute int
	// LastResetAt is when the counter was last zeroed, by the schedule or by
	// hand. The schedule compares against this rather than against a stored
	// "next due", so a panel that was off across a reset day catches up on its
	// next start instead of losing the month.
	LastResetAt *time.Time

	Note      string
	CreatedAt time.Time
}

// ResetSchedule is the monthly schedule the counter actually follows, with a
// day of zero meaning none.
//
// An explicit ResetDay wins. An account with neither a reset day nor an expiry
// resets on the monthly anniversary of its creation instead: with nothing else
// to end a period, its usage would otherwise only ever grow. An account with an
// expiry and no reset day keeps no schedule; its counter is cleared when it
// expires.
func (u *User) ResetSchedule() (day, hour, minute int) {
	if u.ResetDay >= 1 && u.ResetDay <= 31 {
		return u.ResetDay, u.ResetHour, u.ResetMinute
	}
	if u.ExpiresAt == nil && !u.CreatedAt.IsZero() {
		c := u.CreatedAt.In(time.Local)
		return c.Day(), c.Hour(), c.Minute()
	}
	return 0, 0, 0
}

// Active reports whether the user should currently be present in the user list
// pushed to nodes. Everything that can revoke access is decided here, in one
// place, so the hub never has to reimplement it.
func (u *User) Active(now time.Time) bool {
	if !u.Enabled {
		return false
	}
	// Equality is expired too: an operator-selected minute is an exact cutoff,
	// not an extra second of access.
	if u.ExpiresAt != nil && !now.Before(*u.ExpiresAt) {
		return false
	}
	if u.TrafficLimit > 0 && u.TrafficUsed >= u.TrafficLimit {
		return false
	}
	return true
}

type Node struct {
	SortOrder int   // subscription group order, smaller values come first
	RateMilli int64 // 1000 = 1x; 0 does not consume quota
	// Dashboard statistics have their own optional monthly period. They measure
	// raw bytes carried by this node and never affect a user's quota.
	StatsResetDay    int
	StatsResetHour   int
	StatsResetMinute int
	StatsUp          int64
	StatsDown        int64
	StatsLastResetAt *time.Time
	ID               int64
	Name             string

	// TokenHash is bcrypt of the join token, kept for nodes created before
	// TokenSHA existed. TokenSHA is SHA-256 of the same token, hex, and is what
	// authentication actually looks up — a join token is 32 random bytes, so
	// there is nothing for bcrypt's slowness to defend against, and a linear
	// scan of bcrypt hashes is a denial of service waiting to be found.
	//
	// TokenSHA is empty only for a node whose token was minted before the
	// column existed; it fills itself in on that node's next handshake.
	TokenHash string
	TokenSHA  string
	// JoinToken is the token itself, set only when a node is created; it is
	// not read back with the node (see Store.NodeJoinToken).
	JoinToken string
	// Address is what clients connect to — a domain, or a bare IP for Reality
	// and Shadowsocks. It is not how the panel reaches the node: nodes dial the
	// panel, so the panel never needs a route to them.
	Address string
	Country string
	Enabled bool
	// OutboundIP is which IP family the node prefers when a site it dials has
	// both: "" for the core's default (IPv4 first), or one of the
	// service.OutboundIP* values. Only outbound; how clients reach the node is
	// Address's business.
	OutboundIP string
	LastSeenAt *time.Time
	Version    string
	CreatedAt  time.Time
}

func (n *Node) RateText() string { return strconv.FormatFloat(float64(n.RateMilli)/1000, 'f', -1, 64) }

type Inbound struct {
	SortOrder int // order within the node's subscription group
	ID        int64
	NodeID    int64
	Tag       string
	Protocol  string
	Port      int

	// Address is where clients should be told to connect for this inbound, when
	// that is not the node's own address. The case it exists for is a relay:
	// another host forwards a port straight through, so clients dial the relay
	// and the node never appears in a subscription. That is a property of one
	// inbound — the same node can have one port relayed and the rest direct.
	//
	// Empty means the node's address, which is almost every inbound.
	//
	// This is the *external* form: some host the panel knows nothing about,
	// running realm or nginx stream. RelayNodeID below is the same idea done by
	// a node this panel already manages, and the two are mutually exclusive.
	Address string

	// RelayNodeID is another node that carries this inbound's traffic: it runs a
	// `direct` listener on RelayPort and copies bytes to this node's port. Zero
	// means clients reach this inbound directly.
	//
	// Nothing is decrypted on the way through, so the origin node still
	// terminates the protocol and still sees every user individually. That is
	// the whole point of relaying at layer 4 instead of chaining proxies.
	RelayNodeID int64
	RelayPort   int

	// PublicPort is the port this inbound is reachable on at its node's
	// address, for a NAT VPS that forwards a provider-assigned external port to
	// Port. Zero means the same as Port. Subscriptions and relay listeners
	// dial ReachPort; the node itself still listens on Port.
	PublicPort int

	// Config is the sing-box inbound object, with an empty users array. Users
	// are pushed separately so they can be hot-swapped without rebuilding the
	// listener.
	//
	// It keeps that shape for an Xray inbound too, and is translated into
	// Xray's format only when the node's configuration is built (see
	// service/xray.go): every edit, rename and lookup reads one shape.
	Config string
	// Client holds the parameters a client needs but the server does not:
	// Reality's public key and short id, the SNI, the flow. Derived once when
	// the inbound is created rather than recomputed per subscription.
	Client string

	// Core is the program that serves this inbound on its node: "" for
	// sing-box, CoreXray for Xray. Fixed at creation, like the protocol.
	Core string

	Enabled bool
}

// ReachPort is the port on the node's address that reaches this inbound from
// outside: PublicPort behind NAT, Port otherwise.
func (in *Inbound) ReachPort() int {
	if in.PublicPort > 0 {
		return in.PublicPort
	}
	return in.Port
}
