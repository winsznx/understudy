package saveset

import "strings"

// NeverCopyDisplay is the never-copy list as Settings shows it: home paths
// as ~/…, plus the name rules that apply at any depth. It can't be shortened.
func NeverCopyDisplay() []string {
	const home = "/home/sprite"
	var out []string
	for _, p := range DefaultNeverCopy(home) {
		if rest, ok := strings.CutPrefix(p, home+"/"); ok {
			if rest == ".understudy" {
				continue
			}
			out = append(out, "~/"+rest)
			continue
		}
		out = append(out, p+"/")
	}
	return append(out, "**/.env", "**/.env.* (except .env.example)", "*.pem", "*.key", "id_rsa*", "id_ed25519*")
}
