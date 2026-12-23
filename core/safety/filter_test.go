package safety

import "testing"

func TestTemplatesOfEnvFilesAreOrdinary(t *testing.T) {
	for _, s := range []string{"copy .env.example first", "see .env.sample", ".env.template is in the repo"} {
		if got := Scan(s); got != 0 {
			t.Errorf("%q flagged as %s", s, got)
		}
	}
	if Scan("copy .env.example to .env") != CredentialAccess {
		t.Error("the real .env must still be flagged")
	}
}
