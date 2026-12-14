-- Migration 053: IVR por Telnyx (docs/superpowers/specs/2026-12-02-ivr-telnyx-design.md).
--
-- communication_calls: el id de llamada de Telnyx (call_control_id) es más largo que el de Bird, y
-- con Telnyx el bot conoce la tecla, la causa del colgado y la hora de respuesta.
-- ivr_recordings: cada grabación vive en Telnyx (respaldo, IVR_RECORDING_TELNYX_DAYS) y en el
-- servidor (IVR_RECORDING_LOCAL_DAYS); la fila dice dónde está y cuándo se borró de cada lado.
ALTER TABLE communication_calls
    MODIFY bird_call_id VARCHAR(255) NULL,
    ADD COLUMN provider VARCHAR(10) NULL,
    ADD COLUMN dtmf_keys VARCHAR(10) NULL,
    ADD COLUMN hangup_cause VARCHAR(40) NULL,
    ADD COLUMN answered_at TIMESTAMP NULL;

CREATE TABLE IF NOT EXISTS ivr_recordings (
    call_id             VARCHAR(255) NOT NULL PRIMARY KEY,
    telnyx_recording_id VARCHAR(64)  NOT NULL,
    appointment_id      VARCHAR(50)  NULL,
    local_path          VARCHAR(255) NULL,
    bytes               BIGINT       NULL,
    duration_ms         BIGINT       NULL,
    recorded_at         TIMESTAMP    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    downloaded_at       TIMESTAMP    NULL,
    telnyx_deleted_at   TIMESTAMP    NULL,
    local_deleted_at    TIMESTAMP    NULL,
    attempts            INT          NOT NULL DEFAULT 0,
    last_error          VARCHAR(255) NULL,
    UNIQUE KEY uq_ivr_recordings_telnyx (telnyx_recording_id),
    INDEX idx_ivr_recordings_recorded (recorded_at),
    INDEX idx_ivr_recordings_downloaded (downloaded_at)
);
