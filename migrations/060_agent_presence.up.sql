-- Presencia de asesores (Néctar y Bird): cambios, huecos, latido, directorio de Bird,
-- vínculos manuales y ventanas del turno. Repetible: si queda a medias, se puede volver a correr.
CREATE TABLE IF NOT EXISTS agent_presence_changes (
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

CREATE TABLE IF NOT EXISTS agent_presence_gaps (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  platform ENUM('nectar','bird') NOT NULL,
  gap_from DATETIME NOT NULL,
  gap_to DATETIME NOT NULL,
  UNIQUE KEY uq_gaps (platform, gap_from)
);

-- Contrato del lector: mientras la captura está caída o apagada, la última fila de cada asesor sigue
-- «abierta». Todo lo posterior a last_ok_at + 3 min (por plataforma) es «sin dato», además de los
-- tramos de agent_presence_gaps; el último estado no se alarga más allá de eso.
CREATE TABLE IF NOT EXISTS agent_presence_heartbeat (
  platform ENUM('nectar','bird') NOT NULL PRIMARY KEY,
  last_ok_at DATETIME NOT NULL
);

CREATE TABLE IF NOT EXISTS bird_agents (
  id VARCHAR(64) NOT NULL PRIMARY KEY,
  name VARCHAR(150) NOT NULL,
  email VARCHAR(190) NULL,
  active TINYINT(1) NOT NULL DEFAULT 1,
  inactive_since DATETIME NULL,
  synced_at DATETIME NOT NULL,
  KEY idx_bird_agents_email (email)
);

-- MySQL no tiene ADD ... IF NOT EXISTS: cada ALTER se arma solo si falta lo que añade.
SET @ddl = (SELECT IF(COUNT(*) = 0, 'ALTER TABLE nectar_agents ADD COLUMN email VARCHAR(190) NULL', 'DO 0')
    FROM information_schema.columns
    WHERE table_schema = DATABASE() AND table_name = 'nectar_agents' AND column_name = 'email');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @ddl = (SELECT IF(COUNT(*) = 0, 'ALTER TABLE nectar_agents ADD COLUMN inactive_since DATETIME NULL', 'DO 0')
    FROM information_schema.columns
    WHERE table_schema = DATABASE() AND table_name = 'nectar_agents' AND column_name = 'inactive_since');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @ddl = (SELECT IF(COUNT(*) = 0, 'ALTER TABLE nectar_agents ADD KEY idx_nectar_agents_email (email)', 'DO 0')
    FROM information_schema.statistics
    WHERE table_schema = DATABASE() AND table_name = 'nectar_agents' AND index_name = 'idx_nectar_agents_email');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

CREATE TABLE IF NOT EXISTS agent_links (
  bird_agent_id VARCHAR(64) NOT NULL,
  nectar_agent_id BIGINT NOT NULL,
  linked TINYINT(1) NOT NULL,
  changed_by VARCHAR(150) NOT NULL,
  changed_at DATETIME NOT NULL,
  PRIMARY KEY (bird_agent_id, nectar_agent_id)
);

CREATE TABLE IF NOT EXISTS agent_links_log (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  bird_agent_id VARCHAR(64) NOT NULL,
  nectar_agent_id BIGINT NOT NULL,
  linked TINYINT(1) NOT NULL,
  changed_by VARCHAR(150) NOT NULL,
  changed_at DATETIME NOT NULL
);

CREATE TABLE IF NOT EXISTS agent_shift_windows (
  day DATE NOT NULL,
  channel ENUM('chats','calls') NOT NULL,
  windows JSON NOT NULL,
  updated_at DATETIME NOT NULL,
  PRIMARY KEY (day, channel)
);
