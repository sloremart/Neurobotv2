-- Migration 058: observabilidad del asistente con IA (bitácora de mensajes, causa y lectura de la orden).
--
-- ai_agent_messages: la conversación del asistente con el paciente, ya ENMASCARADA por el repositorio
-- (sin correos ni números de 7+ dígitos), de a lo sumo 1.000 caracteres por mensaje; se borra por retención.
-- ai_agent_conversations: modelo usado, causa del cierre, resumen del traspaso (enmascarado) y los tokens
-- de la segunda lectura de la orden (modelo aparte).
-- ai_agent_actions.detail: solo valores de listas cerradas (opción del menú, CUPS decidido, número de llamadas).
CREATE TABLE IF NOT EXISTS ai_agent_messages (
    id              BIGINT      NOT NULL AUTO_INCREMENT PRIMARY KEY,
    conversation_id BIGINT      NOT NULL,
    seq             INT         NOT NULL,
    role            VARCHAR(20) NOT NULL,
    `text`          TEXT        NOT NULL,
    created_at      DATETIME    NOT NULL,
    UNIQUE KEY uq_ai_agent_messages_conv_seq (conversation_id, seq),
    CONSTRAINT fk_ai_agent_messages_conv FOREIGN KEY (conversation_id)
        REFERENCES ai_agent_conversations (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

ALTER TABLE ai_agent_conversations
    ADD COLUMN cause               VARCHAR(40) NULL,
    ADD COLUMN model               VARCHAR(80) NULL,
    ADD COLUMN handoff_summary     TEXT        NULL,
    ADD COLUMN order_model         VARCHAR(80) NULL,
    ADD COLUMN order_input_tokens  INT         NOT NULL DEFAULT 0,
    ADD COLUMN order_output_tokens INT         NOT NULL DEFAULT 0;

ALTER TABLE ai_agent_actions
    ADD COLUMN detail VARCHAR(40) NULL;
