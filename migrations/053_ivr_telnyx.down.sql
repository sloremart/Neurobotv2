DROP TABLE IF EXISTS ivr_recordings;
ALTER TABLE communication_calls
    DROP COLUMN answered_at,
    DROP COLUMN hangup_cause,
    DROP COLUMN dtmf_keys,
    DROP COLUMN provider,
    MODIFY bird_call_id VARCHAR(100) NULL;
