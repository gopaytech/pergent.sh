-- Every pod keeps the instances, the models and the skills of the repositories
-- in memory. These triggers tell all pods that a row changed, inside the
-- transaction that changed it, so no write can forget to do it. They fire for
-- each statement, also for one that changed no row. Postgres sends equal messages
-- of one transaction only once.
--
-- It only adds. A message that nobody listens to does nothing, so the previous
-- release works on this database, and what it writes reaches this release too.
CREATE FUNCTION signal_config_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('pergent_sh', '{"kind":"config"}');
    RETURN NULL;
END $$;

CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON instances FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();
CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON instance_secrets FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();
CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON llm_models FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();
CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON team_models FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();
CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON teams FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();
CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON team_repos FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();
CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON library_skills FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();
CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON team_skills FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();
CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON rule_sets FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();
CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON repo_defaults FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();
CREATE TRIGGER config_changed AFTER INSERT OR UPDATE OR DELETE ON dashboard_repos FOR EACH STATEMENT EXECUTE FUNCTION signal_config_changed();
