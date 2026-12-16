-- Migration 056: tokens de la caché de instrucciones del asistente con IA.
--
-- input_tokens (055) cuenta solo la entrada a precio completo; con la caché, lo escrito en ella
-- (cache_creation_input_tokens, ~1,25x) y lo leído (cache_read_input_tokens, ~0,05-0,1x) se cobran
-- distinto y van aparte. Entrada total = input_tokens + cache_write_tokens + cache_read_tokens.
ALTER TABLE ai_agent_conversations
    ADD COLUMN cache_write_tokens INT NOT NULL DEFAULT 0 AFTER output_tokens,
    ADD COLUMN cache_read_tokens  INT NOT NULL DEFAULT 0 AFTER cache_write_tokens;
