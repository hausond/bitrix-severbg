package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/actions"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
	"bitrix-auto/services/video-access/internal/domain/messages"
	"bitrix-auto/services/video-access/internal/domain/requests"
)

// errDealNotFound — сделки с таким ID больше нет на портале.
var errDealNotFound = errors.New("сделка не найдена")

// dealCtx — данные сделки и контакта, читаются с портала при первой
// необходимости (в базе их нет: это ПДн).
type dealCtx struct {
	e  *Engine
	id int64

	dealLoaded bool
	loaded     bool // и сделка, и контакт
	deal       bitrix.Deal
	contact    bitrix.Contact
	hasContact bool
}

// loadDeal читает только сделку (ожиданию псевдопользователя контакт не нужен).
func (dc *dealCtx) loadDeal(ctx context.Context) error {
	if dc.dealLoaded {
		return nil
	}
	found := false
	err := dc.e.d.Portal.ListDeals(ctx, bitrix.DealQuery{IDs: []int64{dc.id}}, func(d bitrix.Deal) bool {
		if d.ID == dc.id {
			dc.deal, found = d, true
			return false
		}
		return true
	})
	if err != nil {
		return err
	}
	if !found {
		return errDealNotFound
	}
	dc.dealLoaded = true
	return nil
}

func (dc *dealCtx) load(ctx context.Context) error {
	if dc.loaded {
		return nil
	}
	if err := dc.loadDeal(ctx); err != nil {
		return err
	}
	if len(dc.deal.ContactIDs) > 0 {
		c, err := dc.e.d.Portal.GetContact(ctx, dc.deal.ContactIDs[0])
		switch {
		case errors.Is(err, bitrix.ErrNotFound):
			// контакт удалён — как будто его нет
		case err != nil:
			return err
		default:
			dc.contact, dc.hasContact = c, true
		}
	}
	dc.loaded = true
	return nil
}

// fieldText — значение поля сделки текстом (варианты списков — их названия).
func (dc *dealCtx) fieldText(code string) string {
	raw, ok := dc.deal.Fields[code]
	if !ok || code == "" {
		return ""
	}
	meta, ok := dc.e.d.Lookup.Fields[code]
	if !ok {
		meta = bitrix.FieldMeta{Code: code}
	}
	return strings.TrimSpace(requests.FormatValue(meta, raw, dc.e.d.Lookup))
}

func (dc *dealCtx) formAddress() docs.Address {
	f := dc.e.opts.Fields
	p := docs.FormParts{City: dc.fieldText(f.City), House: dc.fieldText(f.House), Flat: dc.fieldText(f.Flat)}
	for _, code := range f.Streets {
		p.Streets = append(p.Streets, dc.fieldText(code))
	}
	for _, code := range f.Districts {
		p.Districts = append(p.Districts, dc.fieldText(code))
	}
	return docs.FormAddress(p, f.DistrictCities, dc.e.opts.Check.AddressMaxDistance)
}

func (dc *dealCtx) account() string { return normalizeAccount(dc.fieldText(dc.e.opts.Fields.Account)) }

// emailUnsupported — email на домене из UnsupportedEmailDomains (письма туда не доходят).
func (e *Engine) emailUnsupported(addr string) bool {
	_, domain, ok := strings.Cut(strings.ToLower(strings.TrimSpace(addr)), "@")
	if !ok {
		return false
	}
	for _, d := range e.opts.UnsupportedEmailDomains {
		if domain == strings.ToLower(strings.TrimSpace(d)) {
			return true
		}
	}
	return false
}

// toStaffUnsupportedEmail — email сменился на неподдерживаемый домен после проверки:
// письмо не отправляется, заявка передаётся сотруднику.
func (e *Engine) toStaffUnsupportedEmail(ctx context.Context, r *requests.State) error {
	r.Verdict, r.Route = string(docs.VerdictReview), requests.RouteStaff
	r.Reasons = appendUnique(r.Reasons, ReasonEmailDomainUnsupported)
	e.log.Warn("email жильца на неподдерживаемом домене — письмо не отправляется, заявка передаётся сотруднику", "deal", r.DealID)
	return e.advance(ctx, r, requests.StatusCommenting)
}

func (dc *dealCtx) email() string {
	for _, m := range dc.contact.Emails {
		if v := strings.TrimSpace(m.Value); v != "" {
			return v
		}
	}
	return ""
}

// greeting — обращение к жильцу: имя и отчество из контакта.
func (dc *dealCtx) greeting() string {
	return strings.TrimSpace(dc.contact.Name + " " + dc.contact.SecondName)
}

// modeFor — режим сделки: живой только при Mode=live и только для сделок из
// LiveDeals (шаг 8: тестовые объекты); остальные — теневой.
func (e *Engine) modeFor(dealID int64) string {
	if e.opts.Mode == config.ModeLive && (e.opts.LiveAll || e.opts.LiveDeals[dealID]) {
		return config.ModeLive
	}
	return config.ModeShadow
}

func (e *Engine) shadowDeal(dealID int64) bool { return e.modeFor(dealID) == config.ModeShadow }

// crm и prov — реализации изменений для режима сделки.
func (e *Engine) crm(dealID int64) actions.CRMWriter {
	if e.shadowDeal(dealID) {
		return e.d.ShadowCRM
	}
	return e.d.CRM
}

func (e *Engine) prov(dealID int64) actions.Provisioner {
	if e.shadowDeal(dealID) {
		return e.d.ShadowProvisioner
	}
	return e.d.Provisioner
}

// ---------- шаг: проверка документов ----------

// check скачивает и распознаёт документы, сверяет их и принимает решение.
// Технические ошибки (скачивание, сбой OCR) возвращаются наверх — заявка
// уходит на повтор, а не в REVIEW.
func (e *Engine) check(ctx context.Context, r *requests.State, dc *dealCtx, dir *houses.Directory) error {
	started := e.d.Now()
	r.Status = requests.StatusChecking
	if err := e.d.Store.Save(bg(ctx), r); err != nil {
		return err
	}
	if err := dc.load(ctx); err != nil {
		if errors.Is(err, errDealNotFound) {
			r.Verdict, r.Reasons, r.DoneAt = "", []string{ReasonDealNotFound}, e.d.Now()
			e.log.Warn("сделка не найдена на портале — обработка завершена", "deal", r.DealID)
			return e.advance(ctx, r, requests.StatusDone)
		}
		return err
	}
	f := e.opts.Fields
	formAddr := dc.formAddress()
	in := docs.CheckInput{CheckContact: true, DealAddress: formAddr}

	// Паспорт: документы со всех файлов поля.
	passFiles := bitrix.DealFiles(dc.deal, f.Passport)
	unsupported := 0
	for _, ref := range passFiles {
		data, err := e.download(ctx, ref)
		if errors.Is(err, bitrix.ErrFileTooLarge) {
			unsupported++
			continue
		}
		if err != nil {
			return fmt.Errorf("паспорт, %s: %w", ref, err)
		}
		pf, err := e.d.Proc.RecognizePassport(ctx, data)
		clear(data)
		switch {
		case errors.Is(err, docs.ErrUnsupported):
			unsupported++
		case err != nil:
			return fmt.Errorf("паспорт, %s: %w", ref, err)
		}
		in.Passports = append(in.Passports, pf.Documents...)
	}
	switch {
	case len(passFiles) == 0:
		in.PassportProblem = docs.ReasonPassportMissing
	case unsupported == len(passFiles):
		in.PassportProblem = docs.ReasonPassportUnsupported
	}

	// Контакт.
	if dc.hasContact {
		in.ContactName = dc.contact.FullName()
	}

	// ЕГРН: текст всех файлов поля; при необходимости — запасной OCR.
	eg, err := e.readEGRN(ctx, dc, func(egrn docs.EGRN) bool {
		if e.opts.FallbackAll {
			return false
		}
		return docs.FallbackEnough(in, e.opts.Check)(egrn)
	})
	if err != nil {
		return err
	}
	in.EGRNProblem = eg.problem
	egrn := eg.egrn
	in.EGRN = egrn
	res := docs.Check(in, e.opts.Check)

	var egrnAddr docs.Address
	if egrn.AddressFound {
		egrnAddr = res.EGRNAddress
	}
	account := dc.account()
	loginField := e.loginField(dc)
	dec := decide(decisionInput{
		Check:            res,
		EGRNAddress:      egrnAddr,
		EGRNAddresses:    egrn.Addresses,
		FormAddress:      formAddr,
		Account:          account,
		RequireAccount:   e.formByID(r.Form).RequireAccount,
		HasContact:       dc.hasContact,
		HasEmail:         dc.email() != "",
		EmailUnsupported: e.emailUnsupported(dc.email()),
		LoginFromField:   loginField != "",
		Houses:           dir,
		MaxDist:          e.opts.Check.AddressMaxDistance,
	})

	r.Verdict, r.Reasons, r.HouseID = string(dec.Verdict), dec.Reasons, dec.House.ID
	r.CheckedAt = e.d.Now()
	r.CheckMS = r.CheckedAt.Sub(started).Milliseconds()
	next := requests.StatusReview
	if dec.Verdict == docs.VerdictPass {
		next = requests.StatusPass
		if loginField == "" {
			// Квартира — только в памяти (в базе ПДн нет); после перезапуска
			// восстанавливается по квартире из формы или ЕГРН.
			e.flats[r.DealID] = dec.Flat
		}
	}
	e.log.Info("документы проверены", "deal", r.DealID, "verdict", dec.Verdict, "reasons", joinCodes(dec.Reasons),
		"passport", res.PassportRecognized, "mrz", res.MRZConfirms, "owner_match", res.OwnerMatch.String(),
		"egrn_source", string(eg.source), "egrn_kind", string(egrn.Kind), "ocr_fallback", eg.fallback, "address_source", dec.AddrSource, "address", docs.MaskAddress(dec.HouseAddr),
		"house", dec.House.ID, "flat", dec.Flat != "", "account", account != "", "email", dc.email() != "", "check_ms", r.CheckMS)
	e.logOwnerSimilarity(r.DealID, res)
	return e.advance(ctx, r, next)
}

// logOwnerSimilarity — при несовпадении заявителя с правообладателями: обезличенно
// (первые буквы фамилий и числа), чтобы проверять owner_mismatch на ложные срабатывания.
func (e *Engine) logOwnerSimilarity(dealID int64, res docs.CheckResult) {
	s := res.OwnerSimilarity
	if s.Owners == 0 {
		return
	}
	dist := make([]string, 0, 3)
	for _, d := range s.Dist {
		if d < 0 {
			dist = append(dist, "-")
		} else {
			dist = append(dist, strconv.Itoa(d))
		}
	}
	e.log.Info("сверка с правообладателями: заявитель не найден", "deal", dealID, "certain", s.Certain(),
		"passport_last_initial", s.PassportInitial, "owner_last_initial", s.OwnerInitial,
		"close_parts", fmt.Sprintf("%d/%d", s.CloseParts, s.PartsTotal), "score", fmt.Sprintf("%.2f", s.Score),
		"dist_lfm", strings.Join(dist, "/"), "passport_confident", s.PassportConfident, "mrz", res.MRZConfirms,
		"contact_match", res.ContactMatch.String(), "owners_confident", s.OwnersConfident, "owners", s.Owners)
}

// egrnRead — разбор выписки ЕГРН сделки.
type egrnRead struct {
	egrn     docs.EGRN
	source   docs.SourceKind
	fallback int
	problem  string // нет файлов / неподдерживаемый формат
}

// readEGRN скачивает и распознаёт файлы выписки; enough — достаточно ли
// разобранного, чтобы не запускать запасной OCR (nil — перечитать все фото/сканы).
// Файлы держатся только в памяти и затираются.
func (e *Engine) readEGRN(ctx context.Context, dc *dealCtx, enough func(docs.EGRN) bool) (egrnRead, error) {
	var out egrnRead
	egrnFiles := bitrix.DealFiles(dc.deal, e.opts.Fields.EGRN)
	var texts []string
	// Файлы, распознанные OCR, держатся в памяти до решения о запасном OCR
	// (только если он настроен) и затираются при выходе.
	var ocrFiles []docs.FallbackFile
	defer func() {
		for _, f := range ocrFiles {
			clear(f.Data)
		}
	}()
	unsupported := 0
	for _, ref := range egrnFiles {
		data, err := e.download(ctx, ref)
		if errors.Is(err, bitrix.ErrFileTooLarge) {
			unsupported++
			continue
		}
		if err != nil {
			return out, fmt.Errorf("ЕГРН, %s: %w", ref, err)
		}
		et, err := e.d.Proc.ExtractEGRNText(ctx, data)
		if err == nil && et.UsesOCR() && e.d.Proc.Fallback != nil {
			ocrFiles = append(ocrFiles, docs.FallbackFile{Data: data, Text: et.Text})
		} else {
			clear(data)
		}
		switch {
		case errors.Is(err, docs.ErrUnsupported):
			unsupported++
		case err != nil:
			return out, fmt.Errorf("ЕГРН, %s: %w", ref, err)
		default:
			texts = append(texts, et.Text)
			if out.source == "" || et.Source == docs.SourcePDFText {
				out.source = et.Source
			}
		}
	}
	switch {
	case len(egrnFiles) == 0:
		out.problem = docs.ReasonEGRNMissing
	case len(texts) == 0:
		out.problem = docs.ReasonEGRNUnsupported
	}
	// Если по всем файлам вместе не найдены адрес или правообладатели —
	// фото/сканы перечитываются запасным OCR (по одному, пока он может что-то
	// исправить), тексты добавляются к основным.
	fb, err := e.d.Proc.RunFallback(ctx, texts, ocrFiles, enough)
	if err != nil {
		return out, fmt.Errorf("ЕГРН: %w", err)
	}
	out.egrn, out.fallback = fb.EGRN, fb.Files
	return out, nil
}

func (e *Engine) download(ctx context.Context, ref bitrix.FileRef) ([]byte, error) {
	f, err := e.d.Portal.DownloadFile(ctx, ref, e.opts.MaxFileBytes)
	if err != nil {
		return nil, err
	}
	return f.Data, nil
}

// ---------- шаги PASS: IPEYE ----------

// loginField — значение поля «Логин заявителя» (пусто — не заполнено).
func (e *Engine) loginField(dc *dealCtx) string {
	if f := e.opts.Fields.Login; f != "" {
		return strings.TrimSpace(dc.fieldText(f))
	}
	return ""
}

// loginCandidates — возможные логины жильца: из поля «Логин заявителя», если
// заполнено (сотрудник вписывает его, если у жильца уже есть логин или нужный
// занят), иначе по шаблонам дома с номером квартиры (первый — для нового
// пользователя). Один аккаунт на квартиру. Квартира известна с проверки
// документов (только в памяти); после перезапуска — из формы, иначе ЕГРН заново.
func (e *Engine) loginCandidates(ctx context.Context, r *requests.State, dc *dealCtx, dir *houses.Directory) ([]string, bool, error) {
	if v := e.loginField(dc); v != "" {
		return []string{v}, true, nil
	}
	h, ok := dir.ByID(r.HouseID)
	if !ok || len(h.LoginTemplates()) == 0 {
		return nil, false, fmt.Errorf("у дома %q нет шаблона логина (login_prefix, login_patterns)", r.HouseID)
	}
	flat, ok := e.flats[r.DealID]
	if !ok {
		flat = docs.FlatToken(dc.formAddress().Flat)
		if flat == "" {
			e.log.Info("квартира не в памяти (перезапуск) — выписка ЕГРН читается заново", "deal", r.DealID)
			var err error
			if flat, err = e.recoverFlat(ctx, dc, dir, h); err != nil {
				return nil, false, err
			}
		}
		if flat == "" {
			return nil, false, errors.New("квартира не определена")
		}
		e.flats[r.DealID] = flat
	}
	return h.Logins(flat), false, nil
}

// login — логин жильца в ЛК IPEYE: если пользователь уже есть под любым из
// возможных логинов (без учёта регистра) — его фактический логин, иначе первый
// (по нему сотрудник создаёт нового).
func (e *Engine) login(ctx context.Context, r *requests.State, dc *dealCtx, dir *houses.Directory) (login string, fromField bool, err error) {
	cands, fromField, err := e.loginCandidates(ctx, r, dc, dir)
	if err != nil {
		return "", false, err
	}
	snap, err := e.snapshot(ctx)
	if err != nil {
		return "", false, err
	}
	for _, c := range cands {
		if u, ok := snap.FindUser(c); ok {
			return u.Login, fromField, nil
		}
	}
	return cands[0], fromField, nil
}

// recoverFlat — квартира дома h из выписки ЕГРН (повторное распознавание).
func (e *Engine) recoverFlat(ctx context.Context, dc *dealCtx, dir *houses.Directory, h houses.House) (string, error) {
	eg, err := e.readEGRN(ctx, dc, func(egrn docs.EGRN) bool { return egrn.AddressFound && egrn.Address.Flat != "" })
	if err != nil {
		return "", err
	}
	addrs := eg.egrn.Addresses
	if len(addrs) == 0 && eg.egrn.AddressFound {
		addrs = []docs.Address{eg.egrn.Address}
	}
	for _, a := range addrs {
		if found, res := dir.Find(a, e.opts.Check.AddressMaxDistance); res == houses.Found && found.ID == h.ID {
			return docs.FlatToken(a.Flat), nil
		}
	}
	if len(addrs) == 1 {
		return docs.FlatToken(addrs[0].Flat), nil
	}
	return "", nil
}

// snapshot — состояние ЛК IPEYE, одно на цикл.
func (e *Engine) snapshot(ctx context.Context) (*ipeye.Snapshot, error) {
	if !e.snapLoaded {
		sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		e.snap, e.snapErr = e.d.IPEYE.Snapshot(sctx)
		cancel()
		e.snapLoaded = true
		e.mu.Lock()
		if e.snapErr != nil {
			e.health.IPEYEError = e.snapErr.Error()
		} else {
			e.health.IPEYEError, e.health.IPEYEOKAt = "", e.d.Now()
		}
		e.mu.Unlock()
		if e.snapErr != nil {
			e.log.Error("IPEYE: не удалось прочитать ЛК — заявки с выдачей доступа ждут", "err", e.snapErr.Error())
		}
	}
	return e.snap, e.snapErr
}

// houseForAccess — дом заявки с группами IPEYE.
func houseForAccess(dir *houses.Directory, id string) (houses.House, error) {
	h, ok := dir.ByID(id)
	if !ok || strings.TrimSpace(h.IPEYEGroup) == "" || len(h.IPEYEGroupIDs) == 0 {
		return h, fmt.Errorf("дом %q пропал из справочника или у него нет группы IPEYE (ipeye_group, ipeye_group_ids)", id)
	}
	return h, nil
}

// houseAccess — сверка прав пользователя с домом: обязательные группы
// (required_group_ids, иначе все ipeye_group_ids); при manual_extra камеры
// остальных групп дома (подъезд, этаж) лишними не считаются.
func houseAccess(snap *ipeye.Snapshot, h houses.House, userID int64) (ipeye.AccessCheck, int) {
	required := snap.GroupCameras(h.RequiredGroups())
	var allowed map[string]bool
	if h.ManualExtra {
		allowed = map[string]bool{}
		for _, d := range snap.GroupCameras(h.IPEYEGroupIDs) {
			allowed[d] = true
		}
	}
	return ipeye.CheckAccessWith(snap.UserCameras(userID), required, allowed), len(required)
}

// lookupUser — шаги provisioning и waiting_ipeye_user: ищет псевдопользователя
// по логину и сверяет его права с обязательными камерами дома.
//
//   - нет пользователя: при первом поиске — дело «создать пользователя», дальше — ждём,
//     с напоминаниями ответственному;
//   - права совпадают — смена пароля;
//   - не совпадают — дело «добавить права» (одно на заявку) и ждём исправления.
func (e *Engine) lookupUser(ctx context.Context, r *requests.State, dc *dealCtx, dir *houses.Directory) error {
	if err := dc.loadDeal(ctx); err != nil {
		if errors.Is(err, errDealNotFound) {
			return e.finishEarly(ctx, r, ReasonDealNotFound, "сделка не найдена на портале — обработка завершена")
		}
		return err
	}
	if r.Status == requests.StatusWaitingUser && !e.onSourceStage(dc.deal.StageID) {
		// Сотрудник перевёл сделку сам (например, выдал доступ вручную): не
		// трогаем пароль, который он мог уже сообщить жильцу.
		return e.finishEarly(ctx, r, ReasonDealLeftStage, "сделку перевели с исходной стадии, пока сервис ждал псевдопользователя — обработка завершена")
	}
	h, err := houseForAccess(dir, r.HouseID)
	if err != nil {
		return err
	}
	snap, err := e.snapshot(ctx)
	if err != nil {
		return err
	}
	if len(snap.GroupCameras(h.RequiredGroups())) == 0 {
		// Группы дома в ЛК пусты: удалены или неверные id — выдать доступ не к чему.
		r.Verdict, r.Reasons, r.Route = string(docs.VerdictReview), appendUnique(r.Reasons, ReasonIPEYEGroupEmpty), requests.RouteStaff
		e.log.Warn("IPEYE: в группах дома нет камер — заявка передаётся сотруднику", "deal", r.DealID,
			"house", h.ID, "groups", h.RequiredGroups())
		return e.advance(ctx, r, requests.StatusCommenting)
	}
	login, fromField, err := e.login(ctx, r, dc, dir)
	if err != nil {
		return err
	}
	log := e.log.With("deal", r.DealID, "login", actions.MaskLogin(login), "login_from_field", fromField, "house", h.ID)

	u, found := snap.FindUser(login)
	if !found {
		if r.UserResult == "" {
			r.UserResult = requests.UserRequested
			log.Info("IPEYE: псевдопользователя нет — дело «создать пользователя»")
			return e.advance(ctx, r, requests.StatusRequestingUser)
		}
		return e.keepWaiting(ctx, r, dc, h, login, true, log)
	}
	chk, total := houseAccess(snap, h, u.ID)
	if chk.Match() {
		if r.UserResult == "" {
			r.UserResult = requests.UserExisting
		}
		log.Info("IPEYE: права совпадают с обязательными камерами дома", "cameras", total, "path", r.UserResult)
		r.AccessNote = ""
		return e.advance(ctx, r, requests.StatusSettingPassword)
	}
	sig := chk.Signature()
	if r.UserResult == "" {
		r.UserResult = requests.UserFixRights
	}
	if _, asked, err := e.d.Store.GetAction(ctx, r.DealID, requests.StatusRequestingRights); err != nil {
		return err
	} else if !asked {
		log.Info("IPEYE: права не совпадают — дело «добавить права»", "cameras", total, "diff", sig)
		r.AccessNote = sig
		return e.advance(ctx, r, requests.StatusRequestingRights)
	}
	if sig != r.AccessNote {
		log.Info("IPEYE: расхождение прав изменилось — ждём исправления", "diff", sig)
		r.AccessNote = sig
	}
	return e.keepWaiting(ctx, r, dc, h, login, false, log)
}

// keepWaiting переводит заявку в ожидание до следующей проверки; пора — пишет
// напоминание ответственному.
func (e *Engine) keepWaiting(ctx context.Context, r *requests.State, dc *dealCtx, h houses.House, login string, userMissing bool, log *slog.Logger) error {
	now := e.d.Now()
	first := r.Status != requests.StatusWaitingUser
	if r.WaitingSince.IsZero() {
		r.WaitingSince = now
	}
	waited := now.Sub(r.WaitingSince)
	if waited >= e.opts.RemindAfter && (r.RemindedAt.IsZero() || now.Sub(r.RemindedAt) >= e.opts.RemindEvery) {
		show := login
		if e.shadowDeal(r.DealID) {
			show = actions.MaskLogin(login)
		}
		text, err := e.d.Templates.RenderReminder(messages.Reminder{
			DealID: r.DealID, ResponsibleID: dc.deal.AssignedByID, Login: show, Group: h.IPEYEGroup,
			UserMissing: userMissing, Waiting: humanWait(waited),
		})
		if err != nil {
			return err
		}
		r.Reminders++
		r.RemindedAt = now
		log.Info("IPEYE: напоминание ответственному", "reminder", r.Reminders, "waiting", humanWait(waited), "user_missing", userMissing)
		e.notify(ctx, r, requests.Status(fmt.Sprintf("reminder:%d", r.Reminders)), text)
	}
	r.Status, r.Attempts, r.LastError = requests.StatusWaitingUser, 0, ""
	r.NextAttemptAt = now.Add(e.opts.UserCheckInterval)
	if err := e.d.Store.Save(bg(ctx), r); err != nil {
		return err
	}
	level := slog.LevelDebug
	if first {
		level = slog.LevelInfo
	}
	log.Log(ctx, level, "IPEYE: ждём псевдопользователя", "user_missing", userMissing,
		"next_check", r.NextAttemptAt.Format(time.RFC3339))
	return errPause
}

// notify — комментарий сотруднику, не останавливающий заявку (напоминание):
// не больше одного на step; ошибка только в лог.
func (e *Engine) notify(ctx context.Context, r *requests.State, step requests.Status, text string) {
	_, err := e.runAction(ctx, r, step, policyOnce, func(actx context.Context) (string, error) {
		return "", e.crm(r.DealID).AddTimelineComment(actx, r.DealID, text)
	})
	if err != nil {
		e.log.Error("CRM: комментарий не записан (повторно не пишется)", "deal", r.DealID, "step", step, "err", err.Error())
	}
}

// missingText — чего не хватает в правах, для дела сотруднику (группы и число
// камер, без ПДн).
func missingText(snap *ipeye.Snapshot, chk ipeye.AccessCheck) string {
	byGroup := func(devcodes []string) string {
		count := map[int64]int{}
		for _, dc := range devcodes {
			d, _ := snap.Device(dc)
			count[d.GroupID]++
		}
		ids := make([]int64, 0, len(count))
		for id := range count {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		var parts []string
		for _, id := range ids {
			name := fmt.Sprintf("группа %d", id)
			for _, g := range snap.Groups {
				if g.ID == id {
					name = "«" + g.Name + "»"
				}
			}
			parts = append(parts, fmt.Sprintf("%s (%d кам.)", name, count[id]))
		}
		return strings.Join(parts, ", ")
	}
	var out []string
	if len(chk.Missing) > 0 {
		out = append(out, "просмотр эфира и архива — "+byGroup(chk.Missing))
	}
	if len(chk.NoArchive) > 0 {
		out = append(out, "просмотр архива — "+byGroup(chk.NoArchive))
	}
	if len(chk.Extra) > 0 {
		out = append(out, fmt.Sprintf("уберите доступ к камерам не из групп дома (%d кам.)", len(chk.Extra)))
	}
	if len(chk.Admin) > 0 {
		out = append(out, fmt.Sprintf("снимите права администратора (%d кам.)", len(chk.Admin)))
	}
	return strings.Join(out, "; ")
}

// requestUser — дело сотруднику: создать псевдопользователя (requesting_user) или
// добавить ему права (requesting_rights). Реализация Provisioner может создать
// пользователя сама (Created) — тогда сразу сверка прав.
func (e *Engine) requestUser(ctx context.Context, r *requests.State, dc *dealCtx, dir *houses.Directory, kind actions.RequestKind) error {
	if err := dc.loadDeal(ctx); err != nil {
		return err
	}
	h, err := houseForAccess(dir, r.HouseID)
	if err != nil {
		return err
	}
	login, fromField, err := e.login(ctx, r, dc, dir)
	if err != nil {
		return err
	}
	req := actions.UserRequest{Kind: kind, DealID: r.DealID, ResponsibleID: dc.deal.AssignedByID, Login: login,
		Group: h.IPEYEGroup, ManualExtra: h.ManualExtra}
	snap, err := e.snapshot(ctx)
	if err != nil {
		return err
	}
	step := requests.StatusRequestingUser
	if kind == actions.RequestFixRights {
		step = requests.StatusRequestingRights
		u, ok := snap.FindUser(login)
		if !ok {
			return e.advance(ctx, r, requests.StatusProvisioning) // пользователь пропал — заново
		}
		chk, _ := houseAccess(snap, h, u.ID)
		req.Missing = missingText(snap, chk)
		req.Cameras = append(append([]string(nil), chk.Missing...), chk.NoArchive...)
		req.Unfixable = len(chk.Extra) > 0 || len(chk.Admin) > 0
	} else {
		req.Cameras = snap.GroupCameras(h.RequiredGroups())
	}
	const created = "created"
	res, err := e.runAction(ctx, r, step, policyOnce, func(actx context.Context) (string, error) {
		rr, err := e.prov(r.DealID).RequestUser(actx, req)
		if err != nil {
			return "", err
		}
		if rr.Created {
			return created, nil
		}
		return rr.Ref, nil
	})
	if err != nil {
		return err
	}
	log := e.log.With("deal", r.DealID, "login", actions.MaskLogin(login), "login_from_field", fromField, "house", h.ID)
	if res == created {
		log.Info("IPEYE: выполнено в веб-ЛК — сверка прав", "kind", string(kind), "cameras", len(req.Cameras))
		e.snapLoaded = false // перечитать ЛК
		return e.advance(ctx, r, requests.StatusProvisioning)
	}
	if res != "" && !strings.Contains(","+r.RequestRef+",", ","+res+",") {
		if r.RequestRef != "" {
			r.RequestRef += ","
		}
		r.RequestRef += res
	}
	if r.WaitingSince.IsZero() {
		r.WaitingSince = e.d.Now()
	}
	log.Info("шаг выполнен: дело сотруднику", "kind", string(kind), "request", res, "responsible", dc.deal.AssignedByID)
	return e.keepWaiting(ctx, r, dc, h, login, kind == actions.RequestCreate, log)
}

// setPassword меняет пароль псевдопользователя и возвращает его (только в памяти).
func (e *Engine) setPassword(ctx context.Context, r *requests.State, dc *dealCtx, dir *houses.Directory) (string, error) {
	if err := dc.loadDeal(ctx); err != nil {
		return "", err
	}
	login, _, err := e.login(ctx, r, dc, dir)
	if err != nil {
		return "", err
	}
	password, err := e.d.NewPassword()
	if err != nil {
		return "", err
	}
	if _, err := e.runAction(ctx, r, requests.StatusSettingPassword, policyRedo, func(actx context.Context) (string, error) {
		return "", e.prov(r.DealID).SetPassword(actx, login, password)
	}); err != nil {
		return "", err
	}
	e.log.Info("шаг выполнен: пароль псевдопользователя IPEYE сменён", "deal", r.DealID, "login", actions.MaskLogin(login))
	return password, e.advance(ctx, r, requests.StatusEmailing)
}

// sendEmail отправляет жильцу логин и пароль. В теневом режиме шаблон
// рендерится с заглушками вместо реальных данных.
func (e *Engine) sendEmail(ctx context.Context, r *requests.State, dc *dealCtx, dir *houses.Directory, password string) error {
	if err := dc.load(ctx); err != nil {
		return err
	}
	to := dc.email()
	if to == "" {
		return errors.New("у контакта нет email")
	}
	if e.emailUnsupported(to) {
		return e.toStaffUnsupportedEmail(ctx, r)
	}
	login, _, err := e.login(ctx, r, dc, dir)
	if err != nil {
		return err
	}
	data := messages.AccessEmail{DealID: r.DealID, Name: dc.greeting(), Service: e.formByID(r.Form).ServiceName,
		Login: login, Password: password}
	if e.shadowDeal(r.DealID) {
		data.Name, data.Login, data.Password = "<имя жильца>", "<логин>", "<пароль>"
	}
	subject, body, err := e.d.Templates.RenderEmail(data)
	if err != nil {
		return err
	}
	_, err = e.runAction(ctx, r, requests.StatusEmailing, policyOnce, func(actx context.Context) (string, error) {
		return "", e.crm(r.DealID).SendEmail(actx, actions.Email{
			DealID: r.DealID, ContactID: dc.contact.ID, ResponsibleID: dc.deal.AssignedByID, To: to, Subject: subject, Body: body,
		})
	})
	if err != nil {
		return err
	}
	e.log.Info("шаг выполнен: письмо жильцу", "deal", r.DealID, "contact", dc.contact.ID)
	return e.advance(ctx, r, requests.StatusClosingRequest)
}

// closeRequest закрывает дело сотруднику (если оно было).
func (e *Engine) closeRequest(ctx context.Context, r *requests.State) error {
	if r.RequestRef != "" {
		_, err := e.runAction(ctx, r, requests.StatusClosingRequest, policyIdempotent, func(actx context.Context) (string, error) {
			return "", e.prov(r.DealID).CompleteRequest(actx, r.DealID, r.RequestRef)
		})
		if err != nil {
			return err
		}
		e.log.Info("шаг выполнен: дело сотруднику закрыто", "deal", r.DealID, "request", r.RequestRef)
	}
	return e.advance(ctx, r, requests.StatusMovingStage)
}

// finishEarly завершает заявку без действий с причиной code.
func (e *Engine) finishEarly(ctx context.Context, r *requests.State, code, msg string) error {
	r.Reasons, r.DoneAt = appendUnique(r.Reasons, code), e.d.Now()
	e.log.Warn(msg, "deal", r.DealID, "status", r.Status)
	return e.advance(ctx, r, requests.StatusDone)
}

// onSourceStage — стадия сделки из исходных (очередь сервиса).
func (e *Engine) onSourceStage(stage string) bool {
	for _, s := range e.opts.SourceStages {
		if s == stage {
			return true
		}
	}
	return false
}

// humanWait — длительность ожидания для текста: «5 ч», «2 сут.».
func humanWait(d time.Duration) string {
	if d < 48*time.Hour {
		return fmt.Sprintf("%d ч", int(d.Hours()))
	}
	return fmt.Sprintf("%d сут.", int(d.Hours()/24))
}

// ---------- шаги REVIEW ----------

func (e *Engine) comment(ctx context.Context, r *requests.State) error {
	text, err := e.d.Templates.RenderReview(messages.ReviewComment{
		DealID: r.DealID, Reasons: r.Reasons, HouseID: r.HouseID, Shadow: e.shadowDeal(r.DealID),
	})
	if err != nil {
		return err
	}
	_, err = e.runAction(ctx, r, requests.StatusCommenting, policyOnce, func(actx context.Context) (string, error) {
		return "", e.crm(r.DealID).AddTimelineComment(actx, r.DealID, text)
	})
	if err != nil {
		return err
	}
	e.log.Info("шаг выполнен: комментарий сотруднику", "deal", r.DealID, "reasons", joinCodes(r.Reasons))
	if r.Route == "" {
		r.Route = requests.RouteStaff
	}
	return e.advance(ctx, r, requests.StatusRequestingReview)
}

// ---------- общий шаг: стадия ----------

func (e *Engine) moveStage(ctx context.Context, r *requests.State) error {
	target, next := e.opts.ReviewStage, requests.StatusDone
	switch {
	case r.Verdict == string(docs.VerdictPass):
		target = e.formByID(r.Form).PassStage
	case r.Route == requests.RouteResident:
		// Ждём документы от жильца: вернут сделку на исходную стадию — новая попытка.
		target, next = e.opts.DocumentsStage, requests.StatusWaitingDocuments
	}
	_, err := e.runAction(ctx, r, requests.StatusMovingStage, policyIdempotent, func(actx context.Context) (string, error) {
		return target, e.crm(r.DealID).MoveStage(actx, r.DealID, target)
	})
	if err != nil {
		return err
	}
	r.DoneAt = e.d.Now()
	e.log.Info("заявка обработана", "deal", r.DealID, "form", r.Form, "verdict", r.Verdict, "reasons", joinCodes(r.Reasons),
		"route", r.Route, "stage", target, "house", r.HouseID, "user", r.UserResult, "attempt", r.Attempt)
	return e.advance(ctx, r, next)
}
