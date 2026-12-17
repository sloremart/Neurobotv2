ALTER TABLE ai_agent_actions
    DROP COLUMN detail;

ALTER TABLE ai_agent_conversations
    DROP COLUMN order_output_tokens,
    DROP COLUMN order_input_tokens,
    DROP COLUMN order_model,
    DROP COLUMN handoff_summary,
    DROP COLUMN model,
    DROP COLUMN cause;

DROP TABLE IF EXISTS ai_agent_messages;
