-- Migration 059: llamadas del canal de voz de Bird (docs/superpowers/specs/2026-12-14-metricas-de-voz-design.md).
--
-- voice_calls: una fila por llamada con un paciente, entrante o saliente. Todas las horas son de Bird. outcome es
-- NULL mientras la llamada no esté cerrada. by_flow: la atendió el flujo de Bird, sin motivo de las perdidas: no
-- entra en el porcentaje de atención. phone se enmascara a los 30 días; phone_hash (HMAC) queda.
-- voice_call_notes: lo que solo sabe el bot (motivo, tecla 1, WhatsApp, que contestó un asesor). Tabla aparte: la escribe el motor y el
-- repaso solo la lee, así ninguno pisa al otro.
-- voice_rings: un timbre a un asesor. voice_recordings: audio con copia en el servidor; last_attempt_at espacia los
-- reintentos (voicelog.RetryDelay).
CREATE TABLE IF NOT EXISTS voice_calls (
    call_id           VARCHAR(64)   NOT NULL PRIMARY KEY,
    channel_id        VARCHAR(64)   NOT NULL,
    direction         VARCHAR(10)   NOT NULL,
    phone             VARCHAR(30)   NULL,
    phone_hash        CHAR(64)      NULL,
    status            VARCHAR(20)   NOT NULL,
    hangup_source     VARCHAR(30)   NULL,
    created_at        DATETIME(3)   NOT NULL,
    answered_at       DATETIME(3)   NULL,
    ended_at          DATETIME(3)   NULL,
    agent_id          VARCHAR(64)   NULL,
    agent_name        VARCHAR(120)  NULL,
    agent_answered_at DATETIME(3)   NULL,
    greeting_ms       INT           NULL,
    whatsapp_status   VARCHAR(20)   NULL,
    price             DECIMAL(12,5) NULL,
    currency          CHAR(3)       NULL,
    by_flow           TINYINT(1)    NOT NULL DEFAULT 0,
    outcome           VARCHAR(20)   NULL,
    INDEX idx_voice_calls_created (created_at, direction),
    INDEX idx_voice_calls_hash (phone_hash, created_at)
);

CREATE TABLE IF NOT EXISTS voice_call_notes (
    call_id         VARCHAR(64) NOT NULL PRIMARY KEY,
    reason          VARCHAR(20) NULL,
    key_one         TINYINT(1)  NOT NULL DEFAULT 0,
    answered        TINYINT(1)  NOT NULL DEFAULT 0,
    whatsapp_status VARCHAR(20) NULL,
    greeting_ms     INT         NULL,
    updated_at      TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    INDEX idx_voice_call_notes_updated (updated_at)
);

CREATE TABLE IF NOT EXISTS voice_rings (
    leg_id      VARCHAR(64)  NOT NULL PRIMARY KEY,
    call_id     VARCHAR(64)  NULL,
    agent_id    VARCHAR(64)  NOT NULL,
    agent_name  VARCHAR(120) NULL,
    status      VARCHAR(20)  NOT NULL,
    created_at  DATETIME(3)  NOT NULL,
    ringing_at  DATETIME(3)  NULL,
    answered_at DATETIME(3)  NULL,
    ended_at    DATETIME(3)  NULL,
    INDEX idx_voice_rings_created (created_at),
    INDEX idx_voice_rings_call (call_id)
);

CREATE TABLE IF NOT EXISTS voice_recordings (
    recording_id     VARCHAR(64)  NOT NULL PRIMARY KEY,
    call_id          VARCHAR(64)  NOT NULL,
    recorded_at      DATETIME(3)  NOT NULL,
    duration_sec     INT          NOT NULL DEFAULT 0,
    local_path       VARCHAR(255) NULL,
    bytes            BIGINT       NULL,
    downloaded_at    DATETIME     NULL,
    local_deleted_at DATETIME     NULL,
    attempts         INT          NOT NULL DEFAULT 0,
    last_attempt_at  DATETIME     NULL,
    last_error       VARCHAR(255) NULL,
    INDEX idx_voice_recordings_call (call_id),
    INDEX idx_voice_recordings_pending (downloaded_at, recorded_at)
);

-- Índices de las lecturas por hora de las notas (Notes): voice_call_notes.updated_at y voice_agent_handoffs.sent_at
-- (tabla de la 054).
--
-- El buzón del IVR solo constaba en flow_events, que se borra a los 45 días: la columna se crea aquí y la copia la
-- hace el bot al arrancar (CallRepo.BackfillVoicemail), idempotente. MySQL no tiene ADD ... IF NOT EXISTS: cada
-- ALTER se arma solo si falta, para que repetir esta migración tras una falla a medias no choque con lo ya hecho.
SET @ddl = (SELECT IF(COUNT(*) = 0,
    'ALTER TABLE voice_agent_handoffs ADD INDEX idx_voice_agent_handoffs_sent (sent_at)', 'DO 0')
    FROM information_schema.statistics
    WHERE table_schema = DATABASE() AND table_name = 'voice_agent_handoffs' AND index_name = 'idx_voice_agent_handoffs_sent');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @ddl = (SELECT IF(COUNT(*) = 0,
    'ALTER TABLE communication_calls ADD COLUMN voicemail TINYINT(1) NOT NULL DEFAULT 0', 'DO 0')
    FROM information_schema.columns
    WHERE table_schema = DATABASE() AND table_name = 'communication_calls' AND column_name = 'voicemail');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;
