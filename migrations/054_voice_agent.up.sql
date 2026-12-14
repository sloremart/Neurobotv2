-- Migration 054: agente de voz con IA (docs/superpowers/specs/2026-12-14-agente-voz-design.md).
--
-- voice_agent_calls: una fila por llamada; el contexto de la sesión se vacía a las 24 h de terminar y el
-- teléfono se enmascara a los 30 días (la fila se conserva). session_id es el
-- id pelado de la sesión virtual de la llamada ("voz-" + 32 hex, 36 caracteres).
-- created/confirmed/cancelled: arreglos JSON de ids de cita.
-- voice_agent_actions: una fila por acción del agente, sin argumentos.
-- voice_agent_handoffs: un WhatsApp enviado al pasar a chat; una llamada puede tener dos.
CREATE TABLE IF NOT EXISTS voice_agent_calls (
    call_id         VARCHAR(255) NOT NULL PRIMARY KEY,
    provider        VARCHAR(20)  NOT NULL,
    session_id      VARCHAR(36)  NULL,
    conversation_id VARCHAR(100) NULL,
    phone           VARCHAR(30)  NULL,
    started_at      DATETIME     NOT NULL,
    ended_at        DATETIME     NULL,
    stage           VARCHAR(30)  NULL,
    outcome         VARCHAR(40)  NULL,
    reason          VARCHAR(100) NULL,
    step_json       MEDIUMTEXT   NULL,
    context_json    MEDIUMTEXT   NULL,
    created_json    TEXT         NULL,
    confirmed_json  TEXT         NULL,
    cancelled_json  TEXT         NULL,
    UNIQUE KEY uq_voice_agent_calls_session (session_id),
    INDEX idx_voice_agent_calls_started (started_at)
);

CREATE TABLE IF NOT EXISTS voice_agent_actions (
    id          BIGINT AUTO_INCREMENT PRIMARY KEY,
    call_id     VARCHAR(255) NOT NULL,
    name        VARCHAR(60)  NOT NULL,
    status      VARCHAR(30)  NOT NULL,
    duration_ms BIGINT       NOT NULL DEFAULT 0,
    created_at  TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    INDEX idx_voice_agent_actions_call (call_id)
);

CREATE TABLE IF NOT EXISTS voice_agent_handoffs (
    id           BIGINT AUTO_INCREMENT PRIMARY KEY,
    call_id      VARCHAR(255) NOT NULL,
    handoff_key  VARCHAR(100) NOT NULL,
    sent_at      DATETIME     NOT NULL,
    accepted_at  DATETIME     NULL,
    closed_at    DATETIME     NULL,
    INDEX idx_voice_agent_handoffs_key (handoff_key),
    INDEX idx_voice_agent_handoffs_call (call_id)
);

ALTER TABLE confirmation_log MODIFY channel ENUM('whatsapp', 'ivr', 'voz') NOT NULL;
