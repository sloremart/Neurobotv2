DROP TABLE IF EXISTS agent_shift_windows;
DROP TABLE IF EXISTS agent_links_log;
DROP TABLE IF EXISTS agent_links;
ALTER TABLE nectar_agents
  DROP KEY idx_nectar_agents_email,
  DROP COLUMN inactive_since,
  DROP COLUMN email;
DROP TABLE IF EXISTS bird_agents;
DROP TABLE IF EXISTS agent_presence_heartbeat;
DROP TABLE IF EXISTS agent_presence_gaps;
DROP TABLE IF EXISTS agent_presence_changes;
