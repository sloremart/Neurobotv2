DROP TABLE IF EXISTS agent_shift_windows;
DROP TABLE IF EXISTS agent_links_log;
DROP TABLE IF EXISTS agent_links;

-- Cada ALTER se arma solo si existe lo que quita: así se puede bajar una 060 que quedó a medias.
SET @ddl = (SELECT IF(COUNT(*) > 0, 'ALTER TABLE nectar_agents DROP KEY idx_nectar_agents_email', 'DO 0')
    FROM information_schema.statistics
    WHERE table_schema = DATABASE() AND table_name = 'nectar_agents' AND index_name = 'idx_nectar_agents_email');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @ddl = (SELECT IF(COUNT(*) > 0, 'ALTER TABLE nectar_agents DROP COLUMN inactive_since', 'DO 0')
    FROM information_schema.columns
    WHERE table_schema = DATABASE() AND table_name = 'nectar_agents' AND column_name = 'inactive_since');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @ddl = (SELECT IF(COUNT(*) > 0, 'ALTER TABLE nectar_agents DROP COLUMN email', 'DO 0')
    FROM information_schema.columns
    WHERE table_schema = DATABASE() AND table_name = 'nectar_agents' AND column_name = 'email');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

DROP TABLE IF EXISTS bird_agents;
DROP TABLE IF EXISTS agent_presence_heartbeat;
DROP TABLE IF EXISTS agent_presence_gaps;
DROP TABLE IF EXISTS agent_presence_changes;
