-- Which IP family a node prefers when it dials a site that has both an A and
-- an AAAA record. '' leaves the core's own default (IPv4 first); the other
-- values are sing-box's domain strategies: prefer_ipv6, prefer_ipv4,
-- ipv6_only.
ALTER TABLE nodes ADD COLUMN outbound_ip TEXT NOT NULL DEFAULT '';
