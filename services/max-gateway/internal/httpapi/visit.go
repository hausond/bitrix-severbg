package httpapi

import "net/http"

// Методы Visit*Response: jsonResponse подходит как ответ любого эндпоинта
// strict-сервера (статус и тело уже собраны обработчиком). Позволяет не
// собирать по одному сгенерированному типу ответа на каждый эндпоинт.

// VisitGetHealthzResponse пишет ответ.
func (j jsonResponse) VisitGetHealthzResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetReadyzResponse пишет ответ.
func (j jsonResponse) VisitGetReadyzResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetMetricsResponse пишет ответ.
func (j jsonResponse) VisitGetMetricsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetInfoResponse пишет ответ.
func (j jsonResponse) VisitGetInfoResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListDomophonesResponse пишет ответ.
func (j jsonResponse) VisitListDomophonesResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitRunCheckResponse пишет ответ.
func (j jsonResponse) VisitRunCheckResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetLastCheckResponse пишет ответ.
func (j jsonResponse) VisitGetLastCheckResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListAlertsResponse пишет ответ.
func (j jsonResponse) VisitListAlertsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetAlertStatsResponse пишет ответ.
func (j jsonResponse) VisitGetAlertStatsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitUpdateAlertsResponse пишет ответ.
func (j jsonResponse) VisitUpdateAlertsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitTestAlertResponse пишет ответ.
func (j jsonResponse) VisitTestAlertResponse(w http.ResponseWriter) error { return j.visit(w) }
