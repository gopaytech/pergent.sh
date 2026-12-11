package dashboard

// firstProvider is provider 1, or none.
func (s signIn) firstProvider() jwtProvider {
	if len(s.providers) == 0 {
		return jwtProvider{}
	}
	return s.providers[0]
}
