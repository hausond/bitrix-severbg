package httpapi

import "net/http"

// Методы Visit*Response: jsonResponse подходит как ответ любого эндпоинта
// strict-сервера (тело и статус уже собраны обработчиком).

// VisitCreatePseudoUserResponse пишет ответ.
func (j jsonResponse) VisitCreatePseudoUserResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitDeletePseudoUserResponse пишет ответ.
func (j jsonResponse) VisitDeletePseudoUserResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetAccountBalanceResponse пишет ответ.
func (j jsonResponse) VisitGetAccountBalanceResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetHealthzResponse пишет ответ.
func (j jsonResponse) VisitGetHealthzResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetPseudoUserResponse пишет ответ.
func (j jsonResponse) VisitGetPseudoUserResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetReadyzResponse пишет ответ.
func (j jsonResponse) VisitGetReadyzResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetSnapshotResponse пишет ответ.
func (j jsonResponse) VisitGetSnapshotResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGrantPseudoUserWatchResponse пишет ответ.
func (j jsonResponse) VisitGrantPseudoUserWatchResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitSetPseudoUserPasswordResponse пишет ответ.
func (j jsonResponse) VisitSetPseudoUserPasswordResponse(w http.ResponseWriter) error {
	return j.visit(w)
}
