package modules

// SetAfterNoLogin runs f in Schemas.Lock between turning a module's login off and
// ending its sessions, until the returned func puts the hook back.
func SetAfterNoLogin(f func(module string)) func() {
	old := afterNoLogin
	afterNoLogin = f
	return func() { afterNoLogin = old }
}
