package httpapi

import "net/http"

// Методы Visit*Response: jsonResponse подходит как ответ любого эндпоинта
// strict-сервера (тело и статус уже собраны обработчиком).

// VisitCompleteDealTodoResponse пишет ответ.
func (j jsonResponse) VisitCompleteDealTodoResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitCreateDealCommentResponse пишет ответ.
func (j jsonResponse) VisitCreateDealCommentResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitCreateDealTodoResponse пишет ответ.
func (j jsonResponse) VisitCreateDealTodoResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitCreateTestContactResponse пишет ответ.
func (j jsonResponse) VisitCreateTestContactResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitCreateTestDealResponse пишет ответ.
func (j jsonResponse) VisitCreateTestDealResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitDeleteTestContactResponse пишет ответ.
func (j jsonResponse) VisitDeleteTestContactResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitDeleteTestDealResponse пишет ответ.
func (j jsonResponse) VisitDeleteTestDealResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitDownloadDealFileResponse пишет ответ.
func (j jsonResponse) VisitDownloadDealFileResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetContactResponse пишет ответ.
func (j jsonResponse) VisitGetContactResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetCurrentUserResponse пишет ответ.
func (j jsonResponse) VisitGetCurrentUserResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetDealResponse пишет ответ.
func (j jsonResponse) VisitGetDealResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetHealthzResponse пишет ответ.
func (j jsonResponse) VisitGetHealthzResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetMetricsResponse пишет ответ.
func (j jsonResponse) VisitGetMetricsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetReadyzResponse пишет ответ.
func (j jsonResponse) VisitGetReadyzResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetUserResponse пишет ответ.
func (j jsonResponse) VisitGetUserResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListCategoriesResponse пишет ответ.
func (j jsonResponse) VisitListCategoriesResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListDealActivitiesResponse пишет ответ.
func (j jsonResponse) VisitListDealActivitiesResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListDealFieldsResponse пишет ответ.
func (j jsonResponse) VisitListDealFieldsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListDealProductRowsResponse пишет ответ.
func (j jsonResponse) VisitListDealProductRowsResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListDealsResponse пишет ответ.
func (j jsonResponse) VisitListDealsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListStageHistoryResponse пишет ответ.
func (j jsonResponse) VisitListStageHistoryResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListStagesResponse пишет ответ.
func (j jsonResponse) VisitListStagesResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitSendDealEmailResponse пишет ответ.
func (j jsonResponse) VisitSendDealEmailResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitUpdateDealStageResponse пишет ответ.
func (j jsonResponse) VisitUpdateDealStageResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitUpdateTestContactResponse пишет ответ.
func (j jsonResponse) VisitUpdateTestContactResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitUpdateTestDealResponse пишет ответ.
func (j jsonResponse) VisitUpdateTestDealResponse(w http.ResponseWriter) error { return j.visit(w) }
