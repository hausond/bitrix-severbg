package ipeyegw

import (
	igw "bitrix-auto/clients/go/ipeye-gateway"

	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// fromSnapshot — снимок шлюза в виде *ipeye.Snapshot, как его прочитал бы прямой
// клиент: порядок псевдопользователей, камер и групп — как у IPEYE; пустые
// списки — nil.
func fromSnapshot(s igw.Snapshot) *ipeye.Snapshot {
	out := &ipeye.Snapshot{
		Users:   make([]ipeye.PseudoUser, 0, len(s.PseudoUsers)),
		Devices: make([]ipeye.Device, 0, len(s.Cameras)),
		Groups:  make([]ipeye.Group, 0, len(s.DeviceGroups)),
		TakenAt: s.TakenAt,
	}
	for _, u := range s.PseudoUsers {
		out.Users = append(out.Users, ipeye.PseudoUser{ID: u.PseudoUserId, Login: u.Login})
	}
	for _, c := range s.Cameras {
		d := ipeye.Device{Devcode: c.Devcode, Name: c.Name, GroupID: c.DeviceGroupId, Online: c.Online}
		if c.Description != nil {
			d.Description = *c.Description
		}
		if len(c.Permissions) > 0 {
			d.Permissions = make(map[int64]ipeye.Rights, len(c.Permissions))
			for _, p := range c.Permissions {
				d.Permissions[p.PseudoUserId] = fromRights(p.Rights)
			}
		}
		out.Devices = append(out.Devices, d)
	}
	for _, g := range s.DeviceGroups {
		grp := ipeye.Group{Name: g.Name, ParentID: g.ParentId, ID: g.DeviceGroupId}
		if g.Comment != nil {
			grp.Comment = *g.Comment
		}
		if g.IdSource != nil {
			grp.IDBy = string(*g.IdSource)
		}
		if len(g.Candidates) > 0 {
			grp.Candidates = append([]int64(nil), g.Candidates...)
		}
		if len(g.Cameras) > 0 {
			grp.Cameras = append([]string(nil), g.Cameras...)
		}
		out.Groups = append(out.Groups, grp)
	}
	return out
}

func fromRights(r igw.Rights) ipeye.Rights {
	on := func(p *bool) bool { return p != nil && *p }
	return ipeye.Rights{
		OnlinePlay:       r.Live,
		ArchMap:          r.Archive,
		ArchiveAlarms:    on(r.Alarms),
		ArchAttentions:   on(r.Bookmarks),
		LiveWatchOutside: on(r.LiveOutside),
		LivePTZ:          on(r.Ptz),
		LiveRadio:        on(r.Radio),
		LivePush:         on(r.Push),
		ArchDel:          on(r.ArchiveDelete),
		DevEdit:          on(r.CameraEdit),
		DevDel:           on(r.CameraDelete),
	}
}

func fromSpecial(s igw.SpecialAccess) ipeye.SpecialAccess {
	return ipeye.SpecialAccess{
		SubAdmin:       s.SubAdmin,
		DevicesAdd:     s.DevicesAdd,
		Devices:        s.AllDevices,
		DevicesArchDel: s.DevicesArchiveDelete,
		DevicesDel:     s.DevicesDelete,
		Accounting:     s.Accounting,
		Balance:        s.Balance,
	}
}
