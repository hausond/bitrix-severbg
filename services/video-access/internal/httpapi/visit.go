package httpapi

import "net/http"

// Методы Visit*Response: jsonResponse подходит как ответ любого эндпоинта
// strict-сервера (тело и статус уже собраны обработчиком).

// VisitGetHealthzResponse пишет ответ.
func (j jsonResponse) VisitGetHealthzResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetReadyzResponse пишет ответ.
func (j jsonResponse) VisitGetReadyzResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetMetricsResponse пишет ответ.
func (j jsonResponse) VisitGetMetricsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetStatusResponse пишет ответ.
func (j jsonResponse) VisitGetStatusResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListRequestsResponse пишет ответ.
func (j jsonResponse) VisitListRequestsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetRequestResponse пишет ответ.
func (j jsonResponse) VisitGetRequestResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListJournalResponse пишет ответ.
func (j jsonResponse) VisitListJournalResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitStartCycleResponse пишет ответ.
func (j jsonResponse) VisitStartCycleResponse(w http.ResponseWriter) error { return j.visit(w) }
