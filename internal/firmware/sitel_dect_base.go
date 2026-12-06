package firmware

// IsEngageDECTBase reports whether pid is a runtime Engage DECT base
// (Engage 45 SE, 65 / 65 SE, 75 / 75 SE), excluding legacy Pro bases,
// bootloaders, and Link 400 dongles.
func IsEngageDECTBase(pid uint16) bool {
	profile, ok := sitelDECTProfileForPID(pid)
	return ok && !profile.Legacy && profile.runtime(pid)
}
