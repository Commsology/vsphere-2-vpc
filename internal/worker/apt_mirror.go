package worker

// mirrorScript is the named script with scripts/apt-mirror.sh in front of it: the IBM mirror rewrite that
// bm-pkg-probe.sh and bm-driver-fetch.sh share.
func mirrorScript(name string) (string, error) {
	prelude, err := scripts.ReadFile("scripts/apt-mirror.sh")
	if err != nil {
		return "", err
	}
	body, err := scripts.ReadFile("scripts/" + name)
	if err != nil {
		return "", err
	}
	return string(prelude) + string(body), nil
}
