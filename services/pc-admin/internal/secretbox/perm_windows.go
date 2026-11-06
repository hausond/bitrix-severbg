//go:build windows

package secretbox

import (
	"fmt"
	"os/exec"
	"os/user"
)

// restrictToOwner на Windows права из os.OpenFile не действуют: отключает
// наследование и оставляет полный доступ только текущему пользователю (icacls).
func restrictToOwner(path string) error {
	u, err := user.Current()
	if err != nil {
		return fmt.Errorf("текущий пользователь: %w", err)
	}
	out, err := exec.Command("icacls.exe", path, "/inheritance:r", "/grant:r", "*"+u.Uid+":F").CombinedOutput()
	if err != nil {
		return fmt.Errorf("icacls: %w (%s)", err, out)
	}
	return nil
}
