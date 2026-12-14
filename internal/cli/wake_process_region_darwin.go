//go:build darwin

package cli

import "github.com/avivsinai/agent-message-queue/internal/selfupgrade"

type darwinMappedWakeImage struct {
	Path     string
	Identity wakeFileIdentity
	Size     int64
}

func wakeMappedImage(image selfupgrade.DarwinMappedImage, err error) (darwinMappedWakeImage, error) {
	return darwinMappedWakeImage{Path: image.Path, Identity: wakeFileIdentity(image.Identity), Size: image.Size}, err
}

func inspectDarwinWakeMappedImage(pid int) (darwinMappedWakeImage, error) {
	return wakeMappedImage(selfupgrade.InspectDarwinMappedImage(pid, readDarwinProcessExecutablePath))
}

func inspectDarwinWakeUnlinkedImage(pid int, device, inode uint64) (darwinMappedWakeImage, error) {
	return wakeMappedImage(selfupgrade.InspectDarwinUnlinkedImage(pid, device, inode, readDarwinProcessExecutablePath))
}
