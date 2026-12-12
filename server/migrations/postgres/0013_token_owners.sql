-- MCP tokens belong to the user who minted them (My profile). Tokens minted
-- before this migration keep user_id = '' (legacy, ownerless): they still
-- authenticate, and admins see/revoke them in system settings.

ALTER TABLE api_tokens ADD COLUMN user_id TEXT NOT NULL DEFAULT '';
CREATE INDEX api_tokens_user ON api_tokens(user_id);
