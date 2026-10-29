package ipeye

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// PseudoUser — псевдопользователь ЛК. API отдаёт ещё ФИО, email и комментарий,
// но сервису они не нужны (ПДн) и не читаются.
type PseudoUser struct {
	ID int64
	// Login может содержать ФИО или email жильца: выводить только через MaskLogin.
	Login string
}

// ListPseudoUsers возвращает псевдопользователей ЛК.
func (c *Client) ListPseudoUsers(ctx context.Context) ([]PseudoUser, error) {
	var rows []struct {
		ID    flexInt `json:"id"`
		Login string  `json:"login"`
	}
	if err := c.do(ctx, request{method: "GET", path: membersPath, retry: true}, &rows); err != nil {
		return nil, err
	}
	out := make([]PseudoUser, 0, len(rows))
	for _, r := range rows {
		out = append(out, PseudoUser{ID: int64(r.ID), Login: r.Login})
	}
	return out, nil
}

// Rights — права псевдопользователя на камеру.
type Rights struct {
	OnlinePlay       bool `json:"online_play"`        // просмотр эфира
	ArchMap          bool `json:"arch_map"`           // просмотр архива
	ArchiveAlarms    bool `json:"archive_alarms"`     // тревоги
	ArchAttentions   bool `json:"arch_attentions"`    // закладки
	LiveWatchOutside bool `json:"live_watch_outside"` // просмотр вне сети
	LivePTZ          bool `json:"live_ptz"`
	LiveRadio        bool `json:"live_radio"`
	LivePush         bool `json:"live_push"`
	ArchDel          bool `json:"arch_del"` // удаление из архива
	DevEdit          bool `json:"dev_edit"` // редактирование камеры
	DevDel           bool `json:"dev_del"`  // удаление камеры
}

// Any — есть хоть какое-то право на камеру.
func (r Rights) Any() bool { return r != Rights{} }

// Watch — эфир и архив: то, что выдаётся жильцу.
func (r Rights) Watch() bool { return r.OnlinePlay && r.ArchMap }

// Admin — права администратора: удаление архива, правка или удаление камеры.
func (r Rights) Admin() bool { return r.ArchDel || r.DevEdit || r.DevDel }

// UnmarshalJSON принимает и пустой массив [] (так API отдаёт «прав нет»).
func (r *Rights) UnmarshalJSON(b []byte) error {
	if isEmptyArray(b) || bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		*r = Rights{}
		return nil
	}
	type plain Rights
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*r = Rights(p)
	return nil
}

// Device — камера ЛК.
type Device struct {
	Devcode string
	Name    string
	GroupID int64 // группа устройств; 0 — вне групп
	// Description — описание камеры из ЛК (может быть пустым).
	Description string
	Online      bool
	// Permissions — права псевдопользователей: id псевдопользователя → права.
	Permissions map[int64]Rights
}

// ListDevices возвращает камеры с группой и правами псевдопользователей.
// Флаги расширения ответа API принимает только в теле GET-запроса (в query —
// игнорирует; проверено 2026-10-26).
func (c *Client) ListDevices(ctx context.Context) ([]Device, error) {
	var rows []struct {
		Devcode     string          `json:"devcode"`
		Name        string          `json:"name"`
		Status      json.RawMessage `json:"status"`
		Group       flexInt         `json:"group"`
		Description json.RawMessage `json:"description"`
		Permissions json.RawMessage `json:"permissions"`
	}
	rq := request{method: "GET", path: "/devices", body: map[string]bool{"groups": true, "permissions": true, "description": true}, retry: true}
	if err := c.do(ctx, rq, &rows); err != nil {
		return nil, err
	}
	out := make([]Device, 0, len(rows))
	for _, r := range rows {
		d := Device{Devcode: r.Devcode, Name: r.Name, GroupID: int64(r.Group), Online: truthy(r.Status)}
		// Описание — строка; другой тип (null, объект) считаем отсутствием описания.
		_ = json.Unmarshal(r.Description, &d.Description)
		perms, err := parsePermissions(r.Permissions)
		if err != nil {
			return nil, &Error{Op: "GET /devices", Kind: KindUnexpectedResponse, Err: fmt.Errorf("права камеры: %v", err)}
		}
		d.Permissions = perms
		out = append(out, d)
	}
	return out, nil
}

func parsePermissions(raw json.RawMessage) (map[int64]Rights, error) {
	if len(raw) == 0 || isEmptyArray(raw) || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var m map[string]Rights
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	out := make(map[int64]Rights, len(m))
	for k, v := range m {
		id, err := strconv.ParseInt(k, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("ключ %q: ожидается id псевдопользователя", k)
		}
		out[id] = v
	}
	return out, nil
}

// Group — группа устройств ЛК.
type Group struct {
	Name     string
	ParentID int64 // 0 — корневая
	Comment  string
	// ID — id группы, как в поле group у камер. Список групп API отдаёт без id:
	// он определяется по порядку списка (отсортирован по id; проверено 2026-10-26
	// по названиям камер и ссылкам parent_id) — только когда это однозначно.
	// Иначе 0, а возможные значения — в Candidates. IDBy — как определён:
	// names (по названиям камер), order (по порядку между известными), "" — нет.
	ID         int64
	IDBy       string
	Candidates []int64
	// Cameras — devcode камер группы (только при известном ID; без подгрупп).
	Cameras []string
}

// ListGroups возвращает группы устройств в порядке API, без id.
func (c *Client) ListGroups(ctx context.Context) ([]Group, error) {
	var rows []struct {
		Name     string  `json:"name"`
		ParentID flexInt `json:"parent_id"`
		Comment  string  `json:"comment"`
	}
	if err := c.do(ctx, request{method: "GET", path: "/groups", retry: true}, &rows); err != nil {
		return nil, err
	}
	out := make([]Group, 0, len(rows))
	for _, r := range rows {
		out = append(out, Group{Name: r.Name, ParentID: int64(r.ParentID), Comment: r.Comment})
	}
	return out, nil
}

// ListDeviceGroups возвращает группы устройств с id (если определяется) и составом камер.
func (c *Client) ListDeviceGroups(ctx context.Context) ([]Group, error) {
	groups, err := c.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	devices, err := c.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	AssignGroupIDs(groups, devices)
	return groups, nil
}

// AssignGroupIDs заполняет ID, Candidates и Cameras групп по камерам.
//
// Известные id — группы камер и ссылки parent_id. Список групп упорядочен по id,
// поэтому k-й известный id (по возрастанию) принадлежит группе с позицией от k до
// k+s, где s — число групп без известного id (пустые и не родители). При s = 0
// соответствие однозначно. Иначе ищутся якоря: группа, у которой ровно один из
// возможных id «совпадает по названию» (слова и номера из названия группы есть в
// названиях большинства её камер, например «Сайма» или «6/1»). Между соседними
// якорями id снова расставляются по порядку — однозначно, если групп и id поровну.
func AssignGroupIDs(groups []Group, devices []Device) {
	known := map[int64]bool{}
	cams := map[int64][]string{}
	camNames := map[int64][]string{}
	for _, d := range devices {
		if d.GroupID != 0 {
			known[d.GroupID] = true
			cams[d.GroupID] = append(cams[d.GroupID], d.Devcode)
			camNames[d.GroupID] = append(camNames[d.GroupID], d.Name)
		}
	}
	for _, g := range groups {
		if g.ParentID != 0 {
			known[g.ParentID] = true
		}
	}
	ids := make([]int64, 0, len(known))
	for id := range known {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for i := range groups {
		groups[i].ID, groups[i].IDBy, groups[i].Candidates, groups[i].Cameras = 0, "", nil, nil
	}
	s := len(groups) - len(ids)
	if s < 0 {
		return // id больше, чем групп: порядок не поможет
	}

	// Якоря по названиям камер (pos — позиция группы, idx — индекс id).
	type anchor struct{ pos, idx int }
	var anchors []anchor
	if s > 0 {
		for i := range groups {
			best, bestScore, tie := -1, 0, false
			for j := max(0, i-s); j <= min(i, len(ids)-1); j++ {
				switch sc := nameScore(groups[i].Name, camNames[ids[j]]); {
				case sc > bestScore:
					best, bestScore, tie = j, sc, false
				case sc == bestScore && sc > 0:
					tie = true
				}
			}
			if best >= 0 && !tie {
				anchors = append(anchors, anchor{i, best})
			}
		}
		// Якоря должны идти в том же порядке, что и id; иначе не доверяем ни одному.
		for k := 1; k < len(anchors); k++ {
			a, b := anchors[k-1], anchors[k]
			if b.idx <= a.idx || b.pos-a.pos < b.idx-a.idx {
				anchors = nil
				break
			}
		}
	}
	assign := func(pos, idx int, by string) {
		groups[pos].ID, groups[pos].IDBy, groups[pos].Candidates, groups[pos].Cameras = ids[idx], by, nil, cams[ids[idx]]
	}
	bounds := append(append([]anchor{{-1, -1}}, anchors...), anchor{len(groups), len(ids)})
	for k := 1; k < len(bounds); k++ {
		a, b := bounds[k-1], bounds[k]
		if a.pos >= 0 {
			assign(a.pos, a.idx, "names")
		}
		n, m := b.pos-a.pos-1, b.idx-a.idx-1 // групп и id в отрезке
		slack := n - m
		for x := 0; x < n; x++ {
			pos := a.pos + 1 + x
			if slack == 0 {
				assign(pos, a.idx+1+x, "order")
				continue
			}
			for y := max(0, x-slack); y <= min(x, m-1); y++ {
				groups[pos].Candidates = append(groups[pos].Candidates, ids[a.idx+1+y])
			}
		}
	}
}

// groupNameStop — слова названий групп, не говорящие о доме.
var groupNameStop = map[string]bool{"мкд": true, "ул": true, "улица": true, "дом": true, "д": true, "группа": true, "камеры": true}

// nameTokens — слова и номера названия: слова — первые 5 букв (основа), номера
// («6/1», «17.1/2», «11э», «куг2») — целиком; голые числа до двух цифр пропускаются.
func nameTokens(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '/' || r == '.')
	}) {
		f = strings.Trim(f, "./")
		if f == "" || groupNameStop[f] {
			continue
		}
		hasDigit := strings.IndexFunc(f, unicode.IsDigit) >= 0
		if hasDigit && len(f) <= 2 && strings.IndexFunc(f, func(r rune) bool { return !unicode.IsDigit(r) }) < 0 {
			// Голое «1», «17» есть в номерах любых камер («камера 17-2-1») — не признак дома.
			continue
		}
		if !hasDigit {
			r := []rune(f)
			if len(r) < 3 {
				continue
			}
			f = string(r[:min(5, len(r))])
		}
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// nameScore — сколько слов и номеров из названия группы есть в названиях
// большинства камер (не меньше половины).
func nameScore(group string, cameras []string) int {
	if len(cameras) == 0 {
		return 0
	}
	camToks := make([]map[string]bool, len(cameras))
	for i, c := range cameras {
		camToks[i] = map[string]bool{}
		for _, t := range nameTokens(c) {
			camToks[i][t] = true
		}
	}
	score := 0
	for _, t := range nameTokens(group) {
		n := 0
		for _, ct := range camToks {
			if ct[t] {
				n++
			}
		}
		if 2*n >= len(cameras) {
			score++
		}
	}
	return score
}

// GroupIDConsistent — может ли группа с позицией pos в списке API иметь id
// (по правилу упорядоченности, см. AssignGroupIDs).
func GroupIDConsistent(groups []Group, pos int, id int64) bool {
	if pos < 0 || pos >= len(groups) {
		return false
	}
	for _, c := range groups[pos].Candidates {
		if c == id {
			return true
		}
	}
	return groups[pos].ID == id && id != 0
}

// Snapshot — состояние ЛК на момент чтения: псевдопользователи, камеры с
// правами и группы. Сервис читает его раз за цикл и проверяет по нему все заявки.
type Snapshot struct {
	Users   []PseudoUser
	Devices []Device
	Groups  []Group
	TakenAt time.Time
}

// Snapshot читает псевдопользователей, камеры и группы (три запроса).
func (c *Client) Snapshot(ctx context.Context) (*Snapshot, error) {
	users, err := c.ListPseudoUsers(ctx)
	if err != nil {
		return nil, err
	}
	devices, err := c.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := c.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	AssignGroupIDs(groups, devices)
	return &Snapshot{Users: users, Devices: devices, Groups: groups, TakenAt: c.opts.Now()}, nil
}

// FindUser ищет псевдопользователя по логину: точное совпадение, иначе —
// единственное совпадение без учёта регистра (логин в сделке набирают руками).
func (s *Snapshot) FindUser(login string) (PseudoUser, bool) {
	return findUser(s.Users, login)
}

func findUser(users []PseudoUser, login string) (PseudoUser, bool) {
	login = strings.TrimSpace(login)
	if login == "" {
		return PseudoUser{}, false
	}
	var ci []PseudoUser
	for _, u := range users {
		if u.Login == login {
			return u, true
		}
		if strings.EqualFold(u.Login, login) {
			ci = append(ci, u)
		}
	}
	if len(ci) == 1 {
		return ci[0], true
	}
	return PseudoUser{}, false
}

// UserCameras — камеры, на которые у псевдопользователя есть хоть какое-то право.
func (s *Snapshot) UserCameras(userID int64) map[string]Rights {
	out := map[string]Rights{}
	for _, d := range s.Devices {
		if r, ok := d.Permissions[userID]; ok && r.Any() {
			out[d.Devcode] = r
		}
	}
	return out
}

// GroupCameras — devcode камер, входящих в группы ids (без подгрупп).
func (s *Snapshot) GroupCameras(ids []int64) []string {
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []string
	for _, d := range s.Devices {
		if d.GroupID != 0 && want[d.GroupID] {
			out = append(out, d.Devcode)
		}
	}
	return out
}

// Device ищет камеру по devcode.
func (s *Snapshot) Device(devcode string) (Device, bool) {
	for _, d := range s.Devices {
		if d.Devcode == devcode {
			return d, true
		}
	}
	return Device{}, false
}

// Access — права псевдопользователя.
type Access struct {
	User    PseudoUser
	Cameras map[string]Rights // devcode → права (только камеры с правами)
}

// GetPseudoUserAccess возвращает текущие права псевдопользователя на камеры.
func (c *Client) GetPseudoUserAccess(ctx context.Context, login string) (Access, error) {
	users, err := c.ListPseudoUsers(ctx)
	if err != nil {
		return Access{}, err
	}
	u, ok := findUser(users, login)
	if !ok {
		return Access{}, userNotFound("GET "+membersPath, login)
	}
	devices, err := c.ListDevices(ctx)
	if err != nil {
		return Access{}, err
	}
	s := &Snapshot{Users: users, Devices: devices}
	return Access{User: u, Cameras: s.UserCameras(u.ID)}, nil
}

func userNotFound(op, login string) error {
	return &Error{Op: op, Kind: KindUserNotFound, Err: fmt.Errorf("%w: %s", ErrUserNotFound, MaskLogin(login))}
}

// ChangePassword меняет пароль псевдопользователя. Вне боевого режима — только
// для логинов из TestLogins. Повтор с тем же паролем безопасен (идемпотентно).
func (c *Client) ChangePassword(ctx context.Context, login, password string) error {
	const op = "PATCH " + membersPath
	if password == "" {
		return &Error{Op: op, Kind: KindBadRequest, Err: errors.New("пустой пароль"), NotApplied: true}
	}
	u, err := c.resolveForMutation(ctx, op, login)
	if err != nil {
		return notApplied(err)
	}
	body := map[string]any{"id": u.ID, "password": password}
	return c.do(ctx, request{method: "PATCH", path: membersPath, body: body, mutationID: u.ID, retry: true}, nil)
}

// DeletePseudoUser удаляет псевдопользователя (отзыв доступа). Вне боевого
// режима — только для логинов из TestLogins. После неоднозначной ошибки (сеть,
// 5xx) запрос не повторяется: список псевдопользователей перечитывается, и если
// логина в нём нет — удаление считается выполненным.
func (c *Client) DeletePseudoUser(ctx context.Context, login string) error {
	const op = "DELETE " + membersPath
	u, err := c.resolveForMutation(ctx, op, login)
	if err != nil {
		return notApplied(err)
	}
	err = c.do(ctx, request{method: "DELETE", path: membersPath, body: map[string]any{"id": u.ID}, mutationID: u.ID}, nil)
	var e *Error
	if err == nil || !errors.As(err, &e) || (e.Kind != KindServer && e.Kind != KindTransport) {
		return err
	}
	users, lerr := c.ListPseudoUsers(ctx)
	if lerr != nil {
		return err
	}
	for _, x := range users {
		if x.ID == u.ID {
			return err
		}
	}
	c.log.Warn("ipeye: ответ на удаление не получен, но псевдопользователя больше нет — удаление выполнено",
		"login", MaskLogin(u.Login))
	return nil
}

// resolveForMutation находит псевдопользователя по свежему списку и проверяет,
// что изменение его разрешено (по фактическому логину в ЛК).
func (c *Client) resolveForMutation(ctx context.Context, op, login string) (PseudoUser, error) {
	// Ранний отказ — до любых запросов: не тестовый логин вне боевого режима.
	if !c.opts.Live && !c.test[strings.TrimSpace(login)] {
		if err := c.allowMutation(op, login); err != nil {
			return PseudoUser{}, err
		}
	}
	users, err := c.ListPseudoUsers(ctx)
	if err != nil {
		return PseudoUser{}, err
	}
	u, ok := findUser(users, login)
	if !ok {
		return PseudoUser{}, userNotFound(op, login)
	}
	if err := c.allowMutation(op, u.Login); err != nil {
		return PseudoUser{}, err
	}
	return u, nil
}

// MaskLogin — логин для логов: сгенерированный («ls» + лицевой счёт) — буквы
// префикса и решётки вместо цифр; любой другой (может содержать ФИО или email) —
// первая буква и звёздочки.
func MaskLogin(login string) string {
	r := []rune(strings.TrimSpace(login))
	if len(r) == 0 {
		return "—"
	}
	prefix := 0
	for prefix < len(r) && prefix < 2 && r[prefix] < unicode.MaxASCII && unicode.IsLetter(r[prefix]) {
		prefix++
	}
	generated := prefix > 0 && prefix < len(r)
	for _, x := range r[prefix:] {
		generated = generated && unicode.IsDigit(x)
	}
	out := make([]rune, len(r))
	for i, x := range r {
		switch {
		case generated && i < prefix, !generated && i == 0:
			out[i] = x
		case unicode.IsDigit(x):
			out[i] = '#'
		default:
			out[i] = '*'
		}
	}
	return string(out)
}

// ---------- разбор ----------

// flexInt — число, которое API отдаёт то числом, то строкой ("20746"), то null.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*f = 0
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return fmt.Errorf("ожидалось число, получено %q", s)
		}
		*f = flexInt(v)
		return nil
	}
	var v json.Number
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	n, err := v.Int64()
	if err != nil {
		fl, ferr := v.Float64()
		if ferr != nil {
			return err
		}
		n = int64(fl)
	}
	*f = flexInt(n)
	return nil
}

// truthy — true, 1, "1", "true" (статус камеры API отдаёт то bool, то числом).
func truthy(b json.RawMessage) bool {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	return s == "true" || s == "1"
}

func isEmptyArray(b []byte) bool {
	t := bytes.TrimSpace(b)
	if len(t) < 2 || t[0] != '[' {
		return false
	}
	return len(bytes.TrimSpace(t[1:len(t)-1])) == 0
}
