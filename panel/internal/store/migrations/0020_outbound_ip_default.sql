-- "Prefer IPv4" became the default, stored as ''. A node that had it chosen
-- explicitly gets the default, which means the same thing.
UPDATE nodes SET outbound_ip = '' WHERE outbound_ip = 'prefer_ipv4';
