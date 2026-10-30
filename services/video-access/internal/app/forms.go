package app

import (
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/requests"
	"bitrix-auto/services/video-access/internal/domain/workflow"
	"strings"
)

// ServiceForms — формы заявок для движка из конфига.
func ServiceForms(sc config.Service) []workflow.Form {
	forms := make([]workflow.Form, 0, len(sc.Forms))
	for _, f := range sc.Forms {
		forms = append(forms, workflow.Form{ID: f.ID, Title: requests.NewTitleMatcher(f.TitleContains),
			ServiceName: f.ServiceName, PassStage: f.PassStage,
			ArchiveNotice: strings.TrimSpace(f.ArchiveNotice), RequireAccount: f.AccountRequired()})
	}
	return forms
}
