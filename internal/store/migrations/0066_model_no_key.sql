-- A model entry that needs no API key, such as a model server of your own
-- that takes no key. no_key marks it: only then is an entry with no key
-- usable. A key that is stored but can't be opened still makes the entry
-- unusable, as before.
--
-- It only adds. The previous release never reads no_key, so it reads such an
-- entry as one with no usable key and skips it: a rollback fails safe.
ALTER TABLE llm_models ADD COLUMN no_key boolean NOT NULL DEFAULT false;
ALTER TABLE team_models ADD COLUMN no_key boolean NOT NULL DEFAULT false;
