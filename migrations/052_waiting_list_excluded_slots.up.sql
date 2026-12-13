-- Migration 052: horarios excluidos de una entrada de lista de espera.
--
-- Una inscripción desde «Ninguno me sirve» guarda aquí los horarios que el paciente vio y descartó
-- (arreglo JSON de claves de slot «agenda|médico|hora», services.SlotKey: la lista actual y, si
-- pidió «Ver más», las páginas anteriores de esa misma búsqueda). El aviso de lista de espera (la
-- tarea diaria y la liberación de un cupo) no cuenta esos horarios: solo avisa por OTRO horario.
-- NULL = sin exclusiones (todas las demás entradas, como siempre).
ALTER TABLE waiting_list ADD COLUMN excluded_slots TEXT NULL;
