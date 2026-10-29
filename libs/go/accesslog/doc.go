// Package accesslog пишет журнал входящих HTTP-запросов в log/slog: метод, путь
// без query, статус, длительность, request_id и caller. Тела запросов и ответов,
// заголовки и query не логируются никогда — в них бывают ПДн, пароли и токены.
package accesslog
