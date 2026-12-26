-- The node's join token in plain text, so the operator can look it up again
-- from the Nodes page instead of rotating it. Authentication still goes by
-- token_sha. '' for nodes whose token was minted before this column existed:
-- their token was never stored and stays unknown until it is rotated.
ALTER TABLE nodes ADD COLUMN join_token TEXT NOT NULL DEFAULT '';
