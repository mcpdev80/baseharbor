//go:build !darwin

package podman

import "os"

const localMachinePlatform = false

func verifyMachineFiles(_ string, _ int, _, _, _, _ string) ([3]os.FileInfo, error) {
	return [3]os.FileInfo{}, machineAuthorityError("local Podman Machine authority is only available on macOS")
}
