-- 0006_ic_code_sent — отметка «код активации КТО-ТАМ отправлен по заявке».
--
-- Для движка проведения заявок по кодам КТО-ТАМ (intercom/codeadd.py):
-- идемпотентность — письмо с кодом по заявке отправляем один раз.
ALTER TABLE ic_deals ADD COLUMN code_sent INTEGER DEFAULT 0;
