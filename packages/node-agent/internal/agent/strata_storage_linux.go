package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Control checks the resolved --data-dir before it downloads models. Its private
// HOME is below the model directory, so the upstream home exception does not apply.
func strataProvisionRoot(state, service string) string {
	for _, system := range []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/proc", "/root", "/run", "/sbin", "/sys", "/usr", "/var/lib", "/System", "/Library", "/private/etc"} {
		if (state == system || strings.HasPrefix(state, system+"/")) && !strings.HasPrefix(state, "/run/media/") {
			return filepath.Join(service, strataIdentity(state))
		}
	}
	return state
}

func prepareStrataStorage(state, service string, serviceParentUID uint32) (string, error) {
	root := strataProvisionRoot(state, service)
	if root == state {
		return root, nil // Existing compatible, agent-configured storage.
	}

	// Do not write through links or into a path whose entries another user can
	// replace. /srv is a trusted host directory, not an operator-controlled path.
	parent := filepath.Dir(service)
	if err := os.Mkdir(parent, 0o755); err != nil && !os.IsExist(err) {
		return "", fmt.Errorf("create Strata storage parent: %w", err)
	}
	if err := requireStrataDirectory(parent, serviceParentUID, 0o022); err != nil {
		return "", err
	}
	for _, dir := range []string{service, root} {
		if err := ensurePrivateStrataDirectory(dir); err != nil {
			return "", fmt.Errorf("initialize Strata model storage: %w", err)
		}
	}
	return root, nil
}

// Opening a legacy entry must not block on a FIFO or follow a final symlink.
func openStrataLegacyArchive(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func ensurePrivateStrataDirectory(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	return requireStrataDirectory(dir, uint32(os.Geteuid()), 0o077)
}

func requireStrataDirectory(dir string, uid uint32, forbidden os.FileMode) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uid || !info.IsDir() || info.Mode().Perm()&forbidden != 0 {
		return fmt.Errorf("unsafe Strata storage %s: expected a real directory owned by uid %d with no permissions %#o", dir, uid, forbidden)
	}
	return nil
}
