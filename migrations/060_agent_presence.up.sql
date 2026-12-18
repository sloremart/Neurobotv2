-- Presencia de asesores (Néctar y Bird): cambios, huecos, latido, directorio de Bird,
-- vínculos manuales y ventanas del turno.
CREATE TABLE agent_presence_changes (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  platform ENUM('nectar','bird') NOT NULL,
  agent_id VARCHAR(64) NOT NULL,
  status ENUM('available','busy','away','offline','unknown') NOT NULL,
  raw_status VARCHAR(80) NOT NULL,
  seen_at DATETIME NOT NULL,
  platform_changed_at DATETIME NULL,
  KEY idx_presence_agent (platform, agent_id, seen_at),
  KEY idx_presence_seen (seen_at)
);

CREATE TABLE agent_presence_gaps (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  platform ENUM('nectar','bird') NOT NULL,
  gap_from DATETIME NOT NULL,
  gap_to DATETIME NOT NULL,
  UNIQUE KEY uq_gaps (platform, gap_from)
);

CREATE TABLE agent_presence_heartbeat (
  platform ENUM('nectar','bird') NOT NULL PRIMARY KEY,
  last_ok_at DATETIME NOT NULL
);

CREATE TABLE bird_agents (
  id VARCHAR(64) NOT NULL PRIMARY KEY,
  name VARCHAR(150) NOT NULL,
  email VARCHAR(190) NULL,
  active TINYINT(1) NOT NULL DEFAULT 1,
  inactive_since DATETIME NULL,
  synced_at DATETIME NOT NULL,
  KEY idx_bird_agents_email (email)
);

ALTER TABLE nectar_agents
  ADD COLUMN email VARCHAR(190) NULL,
  ADD COLUMN inactive_since DATETIME NULL,
  ADD KEY idx_nectar_agents_email (email);

CREATE TABLE agent_links (
  bird_agent_id VARCHAR(64) NOT NULL,
  nectar_agent_id BIGINT NOT NULL,
  linked TINYINT(1) NOT NULL,
  changed_by VARCHAR(150) NOT NULL,
  changed_at DATETIME NOT NULL,
  PRIMARY KEY (bird_agent_id, nectar_agent_id)
);

CREATE TABLE agent_links_log (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  bird_agent_id VARCHAR(64) NOT NULL,
  nectar_agent_id BIGINT NOT NULL,
  linked TINYINT(1) NOT NULL,
  changed_by VARCHAR(150) NOT NULL,
  changed_at DATETIME NOT NULL
);

CREATE TABLE agent_shift_windows (
  day DATE NOT NULL,
  channel ENUM('chats','calls') NOT NULL,
  windows JSON NOT NULL,
  updated_at DATETIME NOT NULL,
  PRIMARY KEY (day, channel)
);
