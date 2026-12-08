package worker

// fetchScript is a worker script with clear-tail.sh in front of it. The fetch scripts of the Classic, OVA, Hyper-V and
// OpenShift Virtualization moves call clear_tail after each disk is written, and copy its text into the script they run
// detached.
func fetchScript(name string) ([]byte, error) {
	helper, err := scripts.ReadFile("scripts/clear-tail.sh")
	if err != nil {
		return nil, err
	}
	body, err := scripts.ReadFile("scripts/" + name)
	if err != nil {
		return nil, err
	}
	return append(append(helper, '\n'), body...), nil
}
