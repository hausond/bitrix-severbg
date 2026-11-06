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

// VisitGetInfoResponse пишет ответ.
func (j jsonResponse) VisitGetInfoResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetSSHPublicKeyResponse пишет ответ.
func (j jsonResponse) VisitGetSSHPublicKeyResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetMachineStatusResponse пишет ответ.
func (j jsonResponse) VisitGetMachineStatusResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitRefreshMachineStatusResponse пишет ответ.
func (j jsonResponse) VisitRefreshMachineStatusResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitRefreshAllMachinesResponse пишет ответ.
func (j jsonResponse) VisitRefreshAllMachinesResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitInstallMachineKeyResponse пишет ответ.
func (j jsonResponse) VisitInstallMachineKeyResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitForgetMachineHostKeyResponse пишет ответ.
func (j jsonResponse) VisitForgetMachineHostKeyResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListSoftwareResponse пишет ответ.
func (j jsonResponse) VisitListSoftwareResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitRefreshMachineSoftwareResponse пишет ответ.
func (j jsonResponse) VisitRefreshMachineSoftwareResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitRefreshAllSoftwareResponse пишет ответ.
func (j jsonResponse) VisitRefreshAllSoftwareResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitSearchSoftwareResponse пишет ответ.
func (j jsonResponse) VisitSearchSoftwareResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListSoftwareMachinesResponse пишет ответ.
func (j jsonResponse) VisitListSoftwareMachinesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}
