package httpapi

import "net/http"

// Методы Visit*Response: jsonResponse подходит как ответ любого эндпоинта
// strict-сервера (тело и статус уже собраны обработчиком).

// VisitCreateMachineResponse пишет ответ.
func (j jsonResponse) VisitCreateMachineResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitDeleteMachineResponse пишет ответ.
func (j jsonResponse) VisitDeleteMachineResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetHealthzResponse пишет ответ.
func (j jsonResponse) VisitGetHealthzResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetMachineResponse пишет ответ.
func (j jsonResponse) VisitGetMachineResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetReadyzResponse пишет ответ.
func (j jsonResponse) VisitGetReadyzResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitImportMachinesResponse пишет ответ.
func (j jsonResponse) VisitImportMachinesResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListAuditResponse пишет ответ.
func (j jsonResponse) VisitListAuditResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListMachinesResponse пишет ответ.
func (j jsonResponse) VisitListMachinesResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitUpdateMachineResponse пишет ответ.
func (j jsonResponse) VisitUpdateMachineResponse(w http.ResponseWriter) error { return j.visit(w) }
