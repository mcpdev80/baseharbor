package serviceaccess

// SourcePKIMaterial resolves only the protected source tree at dir and never
// the runtime projection beside it.
//
// ExistingTLSMaterial deliberately lets a complete projection answer first,
// because that is what a consumer of the boundary must see. A caller that
// REBUILDS a projection must not go through it: resolving the source through
// ExistingTLSMaterial would read the projection and project it onto itself, so
// bytes a retirement already dropped from the source survive the rebuild. That
// is how a retired CA stayed trusted after a CA rotation: the retirement wrote
// the new-only bundle to pki/ca.pem, the rebuild re-read the two-certificate
// projection, and the gateway adopted the stale pool again.
//
// Rule: a caller that consumes the boundary reads ExistingTLSMaterial; a caller
// that rebuilds a projection reads this.
func SourcePKIMaterial(policy Policy, dir string) (TLSMaterial, error) {
	return existingTLSMaterialAt(policy, dir)
}
