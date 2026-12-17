-- Migration 055: asistente virtual con IA en la escalación (docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md).
--
-- ai_agent_conversations: una fila por conversación atendida por el asistente. outcome:
-- returned_to_bot | person | ended | cap | human_took_over | error (NULL mientras sigue abierta).
-- ai_agent_actions: una fila por acción del asistente; SIN argumentos (pueden traer datos del paciente).
-- ai_agent_monthly: contador del tope mensual de conversaciones (mes 'AAAA-MM').
CREATE TABLE IF NOT EXISTS ai_agent_conversations (
    id              BIGINT       NOT NULL AUTO_INCREMENT PRIMARY KEY,
    session_id      VARCHAR(36)  NOT NULL,
    conversation_id VARCHAR(100) NOT NULL,
    reason          VARCHAR(60)  NOT NULL,
    step            VARCHAR(60)  NOT NULL,
    started_at      DATETIME     NOT NULL,
    ended_at        DATETIME     NULL,
    outcome         VARCHAR(30)  NULL,
    turns           INT          NOT NULL DEFAULT 0,
    input_tokens    INT          NOT NULL DEFAULT 0,
    output_tokens   INT          NOT NULL DEFAULT 0,
    INDEX idx_ai_agent_conv_started (started_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS ai_agent_actions (
    id              BIGINT      NOT NULL AUTO_INCREMENT PRIMARY KEY,
    conversation_id BIGINT      NOT NULL,
    name            VARCHAR(60) NOT NULL,
    result          VARCHAR(30) NOT NULL,
    ms              INT         NOT NULL DEFAULT 0,
    created_at      DATETIME    NOT NULL,
    INDEX idx_ai_agent_actions_conv (conversation_id),
    CONSTRAINT fk_ai_agent_actions_conv FOREIGN KEY (conversation_id)
        REFERENCES ai_agent_conversations (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS ai_agent_monthly (
    month   CHAR(7) NOT NULL PRIMARY KEY,
    `count` INT     NOT NULL DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
