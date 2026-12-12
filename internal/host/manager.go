package host

import (
	"crypto/sha256"
	"encoding/hex"
)

// WebviewProfilePrefix + ManagerRootKey(root) names the root's WebView2 user data directory
// under %LOCALAPPDATA%\ModAVD: the manager's window child uses it, and the manager cleans it up
// like the Edge profile.
const WebviewProfilePrefix = "ui-wv2-"

// ManagerRootKey identifies a manager's local state and browser profile for a ModAVD root.
func ManagerRootKey(path string) string {
	sum := sha256.Sum256([]byte(managerRootIdentity(path)))
	return hex.EncodeToString(sum[:8])
}
