//go:build darwin

package cli

func readWakeBootIDPlatform() string {
	bootID, _ := darwinBootIdentity()
	return bootID
}
