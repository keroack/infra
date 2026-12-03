//go:build linux || darwin

package strategy

func retirementPhysicalIdentity(path string) (string, error) {
	root, err := packageRetentionDirectory(path)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil {
		return "", err
	}
	return physicalLockIdentity(info), nil
}
