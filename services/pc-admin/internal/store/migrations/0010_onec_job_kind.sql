-- Вид задачи 1С (шаг 10.16c): update — обновление платформы, install — установка с нуля на машину без 1С. Вид определяет
-- сервис по состоянию машины в момент запроса. У прежних записей — update.
ALTER TABLE onec_update_jobs ADD COLUMN kind TEXT NOT NULL DEFAULT 'update' CHECK (kind IN ('update', 'install'));
