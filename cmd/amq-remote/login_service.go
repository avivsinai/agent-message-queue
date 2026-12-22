package main

import neutral "github.com/avivsinai/agent-message-queue/internal/loginservice"

const (
	remoteLoginServiceLabel  = "io.github.avivsinai.amq-remote"
	remoteLoginServiceUnit   = "amq-remote.service"
	remoteLoginServiceMarker = "written by amq-remote service install"
)

// remoteLoginServiceDefinition supplies the identity shared by the remote
// reader and installer.
func remoteLoginServiceDefinition() neutral.Unit {
	return neutral.Unit{Program: "amq-remote", Label: remoteLoginServiceLabel, Name: remoteLoginServiceUnit, Marker: remoteLoginServiceMarker}
}

func remoteLoginServicePath() (string, error) { return remoteLoginServiceDefinition().Path() }

// remoteInstalledLoginService is what a unit file at the service path says.
type remoteInstalledLoginService struct {
	Owned      bool   // the file exists and service install wrote it
	Exe        string // the binary it runs
	Root       string // the root it runs up for
	PathEnv    string // the PATH stored in the unit
	HasPathEnv bool   // the unit has a PATH setting, including an empty one
	Raw        []byte
}

// readRemoteLoginService reads the unit at path. It refuses a file service
// install did not write, so install and uninstall never touch another
// program's unit.
func readRemoteLoginService(path string) (remoteInstalledLoginService, error) {
	st, err := remoteLoginServiceDefinition().Installed(path)
	if err != nil {
		return remoteInstalledLoginService{}, err
	}
	out := remoteInstalledLoginService{Owned: st.Owned, PathEnv: st.PathEnv, HasPathEnv: st.HasPathEnv, Raw: st.Raw}
	if len(st.Args) == 4 && st.Args[1] == "up" && st.Args[2] == "--root" {
		out.Exe, out.Root = st.Exe, st.Args[3]
	}
	return out, nil
}
