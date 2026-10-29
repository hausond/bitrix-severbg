package httpapi

import (
	"sort"

	"bitrix-auto/services/ipeye-gateway/internal/httpapi/gen"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
)

// Перевод типов адаптера IPEYE в модели контракта. Порядок псевдопользователей,
// камер и групп — как у IPEYE (от порядка групп зависят их восстановленные id);
// права камеры — по возрастанию id псевдопользователя.

func toSnapshot(s *ipeye.Snapshot) gen.Snapshot {
	out := gen.Snapshot{
		TakenAt:      s.TakenAt.UTC(),
		PseudoUsers:  make([]gen.PseudoUser, 0, len(s.Users)),
		Cameras:      make([]gen.Camera, 0, len(s.Devices)),
		DeviceGroups: make([]gen.DeviceGroup, 0, len(s.Groups)),
	}
	for _, u := range s.Users {
		out.PseudoUsers = append(out.PseudoUsers, gen.PseudoUser{PseudoUserId: u.ID, Login: u.Login})
	}
	for _, d := range s.Devices {
		out.Cameras = append(out.Cameras, toCamera(d))
	}
	for _, g := range s.Groups {
		out.DeviceGroups = append(out.DeviceGroups, toDeviceGroup(g))
	}
	return out
}

func toCamera(d ipeye.Device) gen.Camera {
	c := gen.Camera{
		Devcode:       d.Devcode,
		Name:          d.Name,
		DeviceGroupId: d.GroupID,
		Online:        d.Online,
		Permissions:   make([]gen.CameraPermission, 0, len(d.Permissions)),
	}
	if d.Description != "" {
		desc := d.Description
		c.Description = &desc
	}
	ids := make([]int64, 0, len(d.Permissions))
	for id := range d.Permissions {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		c.Permissions = append(c.Permissions, gen.CameraPermission{PseudoUserId: id, Rights: toRights(d.Permissions[id])})
	}
	return c
}

func toDeviceGroup(g ipeye.Group) gen.DeviceGroup {
	out := gen.DeviceGroup{
		Name:          g.Name,
		ParentId:      g.ParentID,
		DeviceGroupId: g.ID,
		Candidates:    append([]int64{}, g.Candidates...),
		Cameras:       append([]string{}, g.Cameras...),
	}
	if g.Comment != "" {
		comment := g.Comment
		out.Comment = &comment
	}
	if g.IDBy != "" {
		src := gen.DeviceGroupIdSource(g.IDBy)
		out.IdSource = &src
	}
	return out
}

// toRights — права камеры; необязательные поля контракта передаются только
// включёнными (выключенное право — поле отсутствует).
func toRights(r ipeye.Rights) gen.Rights {
	flag := func(on bool) *bool {
		if !on {
			return nil
		}
		return &on
	}
	return gen.Rights{
		Live:          r.OnlinePlay,
		Archive:       r.ArchMap,
		Alarms:        flag(r.ArchiveAlarms),
		Bookmarks:     flag(r.ArchAttentions),
		LiveOutside:   flag(r.LiveWatchOutside),
		Ptz:           flag(r.LivePTZ),
		Radio:         flag(r.LiveRadio),
		Push:          flag(r.LivePush),
		ArchiveDelete: flag(r.ArchDel),
		CameraEdit:    flag(r.DevEdit),
		CameraDelete:  flag(r.DevDel),
	}
}

func toSpecial(s ipeye.SpecialAccess) gen.SpecialAccess {
	return gen.SpecialAccess{
		SubAdmin:             s.SubAdmin,
		DevicesAdd:           s.DevicesAdd,
		AllDevices:           s.Devices,
		DevicesArchiveDelete: s.DevicesArchDel,
		DevicesDelete:        s.DevicesDel,
		Accounting:           s.Accounting,
		Balance:              s.Balance,
	}
}

// toAccess — права псевдопользователя по камерам (по devcode) и флаги веб-ЛК.
func toAccess(a ipeye.Access, lk ipeye.LKUser) gen.PseudoUserAccess {
	out := gen.PseudoUserAccess{
		PseudoUserId: a.User.ID,
		Login:        a.User.Login,
		UserGroupId:  lk.GroupID,
		Special:      toSpecial(lk.Special),
		Cameras:      make([]gen.CameraRights, 0, len(a.Cameras)),
	}
	codes := make([]string, 0, len(a.Cameras))
	for d := range a.Cameras {
		codes = append(codes, d)
	}
	sort.Strings(codes)
	for _, d := range codes {
		out.Cameras = append(out.Cameras, gen.CameraRights{Devcode: d, Rights: toRights(a.Cameras[d])})
	}
	return out
}
