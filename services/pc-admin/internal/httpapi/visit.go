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

// VisitRefreshMachinePortsResponse пишет ответ.
func (j jsonResponse) VisitRefreshMachinePortsResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitRefreshAllPortsResponse пишет ответ.
func (j jsonResponse) VisitRefreshAllPortsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitSearchPortsResponse пишет ответ.
func (j jsonResponse) VisitSearchPortsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitRefreshMachineFirewallResponse пишет ответ.
func (j jsonResponse) VisitRefreshMachineFirewallResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitCloseMachinePortResponse пишет ответ.
func (j jsonResponse) VisitCloseMachinePortResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitStartMachineServiceResponse пишет ответ.
func (j jsonResponse) VisitStartMachineServiceResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListMachinePortsResponse пишет ответ.
func (j jsonResponse) VisitListMachinePortsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListFirewallRulesResponse пишет ответ.
func (j jsonResponse) VisitListFirewallRulesResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetPollingResponse пишет ответ.
func (j jsonResponse) VisitGetPollingResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitSetPollingResponse пишет ответ.
func (j jsonResponse) VisitSetPollingResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetOnecResponse пишет ответ.
func (j jsonResponse) VisitGetOnecResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListOnecMachinesResponse пишет ответ.
func (j jsonResponse) VisitListOnecMachinesResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitCheckOnecResponse пишет ответ.
func (j jsonResponse) VisitCheckOnecResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitUpdateMachineOnecResponse пишет ответ.
func (j jsonResponse) VisitUpdateMachineOnecResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetMachineOnecPreflightResponse пишет ответ.
func (j jsonResponse) VisitGetMachineOnecPreflightResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitGetMachineOnecUpdateResponse пишет ответ.
func (j jsonResponse) VisitGetMachineOnecUpdateResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListOnecUpdatesResponse пишет ответ.
func (j jsonResponse) VisitListOnecUpdatesResponse(w http.ResponseWriter) error { return j.visit(w) }

// Базы 1С (шаг 10.17a).

// VisitListMachineOnecBasesResponse пишет ответ.
func (j jsonResponse) VisitListMachineOnecBasesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitRefreshMachineOnecBasesResponse пишет ответ.
func (j jsonResponse) VisitRefreshMachineOnecBasesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitRefreshAllOnecBasesResponse пишет ответ.
func (j jsonResponse) VisitRefreshAllOnecBasesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListFoundOnecBasesResponse пишет ответ.
func (j jsonResponse) VisitListFoundOnecBasesResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListFoundOnecBaseMachinesResponse пишет ответ.
func (j jsonResponse) VisitListFoundOnecBaseMachinesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListOnecBaseCatalogResponse пишет ответ.
func (j jsonResponse) VisitListOnecBaseCatalogResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitCreateOnecBaseResponse пишет ответ.
func (j jsonResponse) VisitCreateOnecBaseResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitCreateOnecBaseFromFoundResponse пишет ответ.
func (j jsonResponse) VisitCreateOnecBaseFromFoundResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitUpdateOnecBaseResponse пишет ответ.
func (j jsonResponse) VisitUpdateOnecBaseResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitDeleteOnecBaseResponse пишет ответ.
func (j jsonResponse) VisitDeleteOnecBaseResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitVerifyMachineOnecBasesResponse пишет ответ.
func (j jsonResponse) VisitVerifyMachineOnecBasesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListOnecBasesMachinesResponse пишет ответ.
func (j jsonResponse) VisitListOnecBasesMachinesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitGetMachineOnecBasesAssignedResponse пишет ответ.
func (j jsonResponse) VisitGetMachineOnecBasesAssignedResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitPutMachineOnecBasesAssignedResponse пишет ответ.
func (j jsonResponse) VisitPutMachineOnecBasesAssignedResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitBulkAssignOnecBasesResponse пишет ответ.
func (j jsonResponse) VisitBulkAssignOnecBasesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitPreviewMachineOnecBasesResponse пишет ответ.
func (j jsonResponse) VisitPreviewMachineOnecBasesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitApplyMachineOnecBasesResponse пишет ответ.
func (j jsonResponse) VisitApplyMachineOnecBasesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitRemoveMachineOnecBasesResponse пишет ответ.
func (j jsonResponse) VisitRemoveMachineOnecBasesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitApplyOnecBasesBulkResponse пишет ответ.
func (j jsonResponse) VisitApplyOnecBasesBulkResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListRoutersResponse пишет ответ.
func (j jsonResponse) VisitListRoutersResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitCreateRouterResponse пишет ответ.
func (j jsonResponse) VisitCreateRouterResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetRoutersCheckBatchResponse пишет ответ.
func (j jsonResponse) VisitGetRoutersCheckBatchResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitCheckRoutersBatchResponse пишет ответ.
func (j jsonResponse) VisitCheckRoutersBatchResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitImportRoutersResponse пишет ответ.
func (j jsonResponse) VisitImportRoutersResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitDeleteRouterResponse пишет ответ.
func (j jsonResponse) VisitDeleteRouterResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetRouterResponse пишет ответ.
func (j jsonResponse) VisitGetRouterResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitUpdateRouterResponse пишет ответ.
func (j jsonResponse) VisitUpdateRouterResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitCheckRouterResponse пишет ответ.
func (j jsonResponse) VisitCheckRouterResponse(w http.ResponseWriter) error { return j.visit(w) }

// Шаг 10.18b: сбор устройств с роутеров.

// VisitCollectRouterResponse пишет ответ.
func (j jsonResponse) VisitCollectRouterResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitCollectRoutersBatchResponse пишет ответ.
func (j jsonResponse) VisitCollectRoutersBatchResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitGetRoutersCollectBatchResponse пишет ответ.
func (j jsonResponse) VisitGetRoutersCollectBatchResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitGetRouterCollectStatusResponse пишет ответ.
func (j jsonResponse) VisitGetRouterCollectStatusResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListRouterClientsResponse пишет ответ.
func (j jsonResponse) VisitListRouterClientsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitSearchRouterClientsResponse пишет ответ.
func (j jsonResponse) VisitSearchRouterClientsResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListRouterNeighborsResponse пишет ответ.
func (j jsonResponse) VisitListRouterNeighborsResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitPutRouterCredentialsResponse пишет ответ.
func (j jsonResponse) VisitPutRouterCredentialsResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitAcceptRouterHostKeyResponse пишет ответ.
func (j jsonResponse) VisitAcceptRouterHostKeyResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// Шаг 10.19a: данные роутера как в Winbox.

// VisitRefreshRouterResponse пишет ответ.
func (j jsonResponse) VisitRefreshRouterResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitRefreshRoutersBatchResponse пишет ответ.
func (j jsonResponse) VisitRefreshRoutersBatchResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitGetRoutersRefreshBatchResponse пишет ответ.
func (j jsonResponse) VisitGetRoutersRefreshBatchResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListRouterSectionsResponse пишет ответ.
func (j jsonResponse) VisitListRouterSectionsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetRouterSectionResponse пишет ответ.
func (j jsonResponse) VisitGetRouterSectionResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetRouterLogResponse пишет ответ.
func (j jsonResponse) VisitGetRouterLogResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListRouterOwnedNatResponse пишет ответ.
func (j jsonResponse) VisitListRouterOwnedNatResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitRouterFilterRuleResponse пишет ответ.
func (j jsonResponse) VisitRouterFilterRuleResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListRouterFilterRulesResponse пишет ответ.
func (j jsonResponse) VisitListRouterFilterRulesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitRouterAddressEntryResponse пишет ответ.
func (j jsonResponse) VisitRouterAddressEntryResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListRouterAddressListResponse пишет ответ.
func (j jsonResponse) VisitListRouterAddressListResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitSnapshotRouterConfigResponse пишет ответ.
func (j jsonResponse) VisitSnapshotRouterConfigResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListRouterConfigSnapshotsResponse пишет ответ.
func (j jsonResponse) VisitListRouterConfigSnapshotsResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitGetRouterConfigSnapshotResponse пишет ответ.
func (j jsonResponse) VisitGetRouterConfigSnapshotResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitDiffRouterConfigResponse пишет ответ.
func (j jsonResponse) VisitDiffRouterConfigResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitRouterClientCommentResponse пишет ответ.
func (j jsonResponse) VisitRouterClientCommentResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitRouterDhcpLeaseResponse пишет ответ.
func (j jsonResponse) VisitRouterDhcpLeaseResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitRouterNatForwardResponse пишет ответ.
func (j jsonResponse) VisitRouterNatForwardResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitDisableRouterServicesResponse пишет ответ.
func (j jsonResponse) VisitDisableRouterServicesResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitInstallRouterAccessResponse пишет ответ.
func (j jsonResponse) VisitInstallRouterAccessResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitInstallRoutersAccessResponse пишет ответ.
func (j jsonResponse) VisitInstallRoutersAccessResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitGetRoutersInstallBatchResponse пишет ответ.
func (j jsonResponse) VisitGetRoutersInstallBatchResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitRestrictRouterSshResponse пишет ответ.
func (j jsonResponse) VisitRestrictRouterSshResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitConfirmRouterSshResponse пишет ответ.
func (j jsonResponse) VisitConfirmRouterSshResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitListRouterEventsResponse пишет ответ.
func (j jsonResponse) VisitListRouterEventsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitAckRouterEventResponse пишет ответ.
func (j jsonResponse) VisitAckRouterEventResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitAckRouterEventsBatchResponse пишет ответ.
func (j jsonResponse) VisitAckRouterEventsBatchResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitGetRoutersSummaryResponse пишет ответ.
func (j jsonResponse) VisitGetRoutersSummaryResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetRoutersPollerResponse пишет ответ.
func (j jsonResponse) VisitGetRoutersPollerResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitEnableRoutersPollerResponse пишет ответ.
func (j jsonResponse) VisitEnableRoutersPollerResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitDisableRoutersPollerResponse пишет ответ.
func (j jsonResponse) VisitDisableRoutersPollerResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitResumeRoutersPollerResponse пишет ответ.
func (j jsonResponse) VisitResumeRoutersPollerResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitEnableRoutersPollingResponse пишет ответ.
func (j jsonResponse) VisitEnableRoutersPollingResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitDisableRoutersPollingResponse пишет ответ.
func (j jsonResponse) VisitDisableRoutersPollingResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// Обслуживание роутеров (шаг 10.22).

// VisitSetRouterMaintenanceAccessResponse пишет ответ.
func (j jsonResponse) VisitSetRouterMaintenanceAccessResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitListRouterBackupsResponse пишет ответ.
func (j jsonResponse) VisitListRouterBackupsResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitCreateRouterBackupResponse пишет ответ.
func (j jsonResponse) VisitCreateRouterBackupResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitDeleteRouterBackupResponse пишет ответ.
func (j jsonResponse) VisitDeleteRouterBackupResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitRebootRouterResponse пишет ответ.
func (j jsonResponse) VisitRebootRouterResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetRouterMaintenanceResponse пишет ответ.
func (j jsonResponse) VisitGetRouterMaintenanceResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitCheckRouterUpdatesResponse пишет ответ.
func (j jsonResponse) VisitCheckRouterUpdatesResponse(w http.ResponseWriter) error { return j.visit(w) }

// VisitGetRoutersUpdatesStatusResponse пишет ответ.
func (j jsonResponse) VisitGetRoutersUpdatesStatusResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitSetRouterApprovedVersionResponse пишет ответ.
func (j jsonResponse) VisitSetRouterApprovedVersionResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitInstallRouterUpdateResponse пишет ответ.
func (j jsonResponse) VisitInstallRouterUpdateResponse(w http.ResponseWriter) error {
	return j.visit(w)
}

// VisitUpgradeRouterFirmwareResponse пишет ответ.
func (j jsonResponse) VisitUpgradeRouterFirmwareResponse(w http.ResponseWriter) error {
	return j.visit(w)
}
