ALTER TABLE communication_calls DROP COLUMN voicemail;
ALTER TABLE voice_agent_handoffs DROP INDEX idx_voice_agent_handoffs_sent;
DROP TABLE IF EXISTS voice_recordings;
DROP TABLE IF EXISTS voice_rings;
DROP TABLE IF EXISTS voice_call_notes;
DROP TABLE IF EXISTS voice_calls;
