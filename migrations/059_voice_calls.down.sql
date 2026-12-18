-- Cada ALTER se arma solo si existe lo que quita: así se puede bajar una 059 que quedó a medias.
SET @ddl = (SELECT IF(COUNT(*) > 0, 'ALTER TABLE communication_calls DROP COLUMN voicemail', 'DO 0')
    FROM information_schema.columns
    WHERE table_schema = DATABASE() AND table_name = 'communication_calls' AND column_name = 'voicemail');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @ddl = (SELECT IF(COUNT(*) > 0, 'ALTER TABLE voice_agent_handoffs DROP INDEX idx_voice_agent_handoffs_sent', 'DO 0')
    FROM information_schema.statistics
    WHERE table_schema = DATABASE() AND table_name = 'voice_agent_handoffs' AND index_name = 'idx_voice_agent_handoffs_sent');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

DROP TABLE IF EXISTS voice_recordings;
DROP TABLE IF EXISTS voice_rings;
DROP TABLE IF EXISTS voice_call_notes;
DROP TABLE IF EXISTS voice_calls;
