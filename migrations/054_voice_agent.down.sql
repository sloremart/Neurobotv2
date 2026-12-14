-- Las filas del canal «voz» no caben en el enum reducido: se borran antes.
DELETE FROM confirmation_log WHERE channel = 'voz';
ALTER TABLE confirmation_log MODIFY channel ENUM('whatsapp', 'ivr') NOT NULL;
DROP TABLE IF EXISTS voice_agent_handoffs;
DROP TABLE IF EXISTS voice_agent_actions;
DROP TABLE IF EXISTS voice_agent_calls;
