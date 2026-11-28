package secretscan

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// persistedOf returns "name@line" of every persisted-field finding in src.
func persistedOf(t *testing.T, src string) []string {
	t.Helper()
	gs, err := ScanGo("x.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range gs.Findings {
		if f.Source == "persisted-field" {
			if f.Kind != "persisted" || f.Class != Plaintext || f.Exposure != 4 {
				t.Errorf("persisted finding %+v: want kind persisted, plaintext, exposure 4", f)
			}
			out = append(out, f.Name)
		}
	}
	sort.Strings(out)
	return out
}

const store = "\nfunc save(s interface{ Save([]byte) error }, v any) error {\n\tb, _ := json.Marshal(v)\n\treturn s.Save(b)\n}\n"

func TestTheWeftPreFixBucketIsCaught(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "persisted", "weft_buckets_prefix.go.txt"))
	if err != nil {
		t.Fatal(err)
	}
	got := persistedOf(t, string(src))
	if len(got) != 1 || got[0] != "secret_access_key" {
		t.Fatalf("persisted = %v, want [secret_access_key]", got)
	}
	// reported once: the same field is not also a config-field input.
	gs, _ := ScanGo("x.go", src)
	for _, f := range gs.Findings {
		if f.Source == "config-field" {
			t.Errorf("duplicate config-field finding %+v", f)
		}
	}
}

func TestAStorageTagIsEnoughOnItsOwn(t *testing.T) {
	for _, tag := range []string{"db", "bson", "gorm", "dynamodbav", "protobuf"} {
		src := "package x\ntype U struct {\n\tPassword string `" + tag + ":\"password\"`\n}\n"
		if got := persistedOf(t, src); len(got) != 1 {
			t.Errorf("tag %s: %v, want one finding", tag, got)
		}
	}
}

func TestAJSONTagNeedsAStoreInTheSameFile(t *testing.T) {
	typ := "package x\nimport \"encoding/json\"\nvar _ = json.Marshal\ntype U struct {\n\tPassword string `json:\"password\"`\n}\n"
	if got := persistedOf(t, typ); len(got) != 0 {
		t.Errorf("marshal without a store: %v, want none", got)
	}
	if got := persistedOf(t, typ+store); len(got) != 1 {
		t.Errorf("marshal and store: %v, want one", got)
	}
	// a store without a marshal is not evidence either.
	only := "package x\ntype U struct {\n\tPassword string `json:\"password\"`\n}\nfunc f(s interface{ Save([]byte) }) { s.Save(nil) }\n"
	if got := persistedOf(t, only); len(got) != 0 {
		t.Errorf("store without marshal: %v, want none", got)
	}
}

func TestSetAndStoreAreNotStores(t *testing.T) {
	src := "package x\ntype U struct {\n\tToken string `json:\"token\"`\n}\nfunc h(w W, v any) {\n\tw.Header().Set(\"a\", \"b\")\n\tm.Store(1, 2)\n\tb, _ := json.Marshal(v)\n\tw.Write(b)\n}\n"
	if got := persistedOf(t, src); len(got) != 0 {
		t.Errorf("%v, want none", got)
	}
}

func TestAnExcludedFieldIsNotFlagged(t *testing.T) {
	src := "package x\ntype U struct {\n\tPassword string `json:\"-\"`\n\tToken string `db:\"-\" json:\"-\"`\n}\n" + store
	if got := persistedOf(t, src); len(got) != 0 {
		t.Errorf("%v, want none", got)
	}
	// excluded from json, stored by db: still flagged.
	src = "package x\ntype U struct {\n\tPassword string `json:\"-\" db:\"password\"`\n}\n"
	if got := persistedOf(t, src); len(got) != 1 {
		t.Errorf("%v, want one", got)
	}
}

func TestAReferenceOrSealedTypeIsNotFlagged(t *testing.T) {
	src := "package x\ntype U struct {\n" +
		"\tPassword  secretsource.Ref `db:\"password\"`\n" +
		"\tToken     SealedBox `db:\"token\"`\n" +
		"\tAPIKey    int `db:\"api_key\"`\n" +
		"\tPasswordFrom string `db:\"password_from\"`\n" +
		"\tTokenFile string `db:\"token_file\"`\n" +
		"\tEncryptedPassword string `db:\"encrypted_password\"`\n" +
		"\tPasswordHash string `db:\"password_hash\"`\n" +
		"\tSecretCiphertext []byte `db:\"secret_ciphertext\"`\n" +
		"\tMaxTokens string `db:\"max_tokens\"`\n" +
		"}\n"
	if got := persistedOf(t, src); len(got) != 0 {
		t.Errorf("%v, want none", got)
	}
}

func TestBytesAndPointersAreFlagged(t *testing.T) {
	src := "package x\ntype U struct {\n\tSecret []byte `db:\"s\"`\n\tToken *string `db:\"t\"`\n\tKeys []string `db:\"k\"`\n}\n"
	if got := persistedOf(t, src); len(got) != 2 {
		t.Errorf("%v, want [Secret Token]", got)
	}
}

func TestAWireMessageIsNotARecord(t *testing.T) {
	for _, n := range []string{"LoginRequest", "CreateReq", "TokenResponse", "Args"} {
		src := "package x\ntype " + n + " struct {\n\tPassword string `db:\"password\"`\n}\n"
		if got := persistedOf(t, src); len(got) != 0 {
			t.Errorf("%s: %v, want none", n, got)
		}
	}
}

func TestAnAnonymousJSONStructIsADecodeTargetNotARecord(t *testing.T) {
	src := "package x\nfunc f() {\n\tvar d struct {\n\t\tToken string `json:\"token\"`\n\t}\n}\n" + store
	if got := persistedOf(t, src); len(got) != 0 {
		t.Errorf("%v, want none", got)
	}
}

func TestAGormTagIsNotTakenForAName(t *testing.T) {
	src := "package x\ntype U struct {\n\tPassword string `gorm:\"index:idx_credentials;type:varchar(60)\"`\n\tName string `gorm:\"index:idx_credentials\"`\n}\n"
	got := persistedOf(t, src)
	if len(got) != 1 || got[0] != "Password" {
		t.Errorf("%v, want [Password]", got)
	}
}

func TestOddCallsAndFieldsAreNotEvidenceNorFindings(t *testing.T) {
	// plain calls, a call on a call, an embedded field, an untagged field and
	// a commented field with a tag: nothing is stored, nothing is flagged.
	src := "package x\ntype U struct {\n\tBase\n\t// the password\n\tPassword string\n\tToken string `json:\"token\"`\n}\nfunc f() {\n\tg()\n\th()()\n\tsave()\n}\n"
	if got := persistedOf(t, src); len(got) != 0 {
		t.Errorf("%v, want none", got)
	}
	// the same file, once it really marshals and stores, flags only the tagged one.
	src += "func s(st S) {\n\tb, _ := json.Marshal(1)\n\tst.Save(b)\n}\n"
	if got := persistedOf(t, src); len(got) != 1 || got[0] != "token" {
		t.Errorf("%v, want [token]", got)
	}
}

func TestABodyIsAWireMessage(t *testing.T) {
	src := "package x\ntype registerBody struct {\n\tToken string `db:\"token\"`\n}\n"
	if got := persistedOf(t, src); len(got) != 0 {
		t.Errorf("%v, want none", got)
	}
}

func TestAnAnonymousStructIsJudgedToo(t *testing.T) {
	src := "package x\nvar v struct {\n\tPassword string `db:\"password\"`\n}\n"
	if got := persistedOf(t, src); len(got) != 1 {
		t.Errorf("%v, want one", got)
	}
}

func TestAReasonedWaiverClearsTheFieldAndAShortOneDoesNot(t *testing.T) {
	waived := "package x\ntype U struct {\n\t// secretscan:waive sealed by the KMS wrapper before it is stored\n\tPassword string `db:\"password\"`\n}\n"
	gs, _ := ScanGo("x.go", []byte(waived))
	if len(gs.Findings) != 0 {
		t.Errorf("waived: %v, want none", gs.Findings)
	}
	trailing := "package x\ntype U struct {\n\tPassword string `db:\"password\"` // secretscan:waive the value is a one-time test fixture\n}\n"
	if gs, _ := ScanGo("x.go", []byte(trailing)); len(gs.Findings) != 0 {
		t.Errorf("trailing waiver: %v, want none", gs.Findings)
	}
	for name, c := range map[string]string{
		"short":  "// secretscan:waive ok",
		"empty":  "// secretscan:waive",
		"absent": "// the password, stored on purpose",
	} {
		src := "package x\ntype U struct {\n\t" + c + "\n\tPassword string `db:\"password\"`\n}\n"
		if got := persistedOf(t, src); len(got) != 1 {
			t.Errorf("%s: %v, want the field kept", name, got)
		}
	}
	// the waiver reads exactly twelve characters, no fewer.
	for n, want := range map[int]int{MinWaiverReason - 1: 1, MinWaiverReason: 0} {
		src := "package x\ntype U struct {\n\t// secretscan:waive " + strings.Repeat("x", n) + "\n\tPassword string `db:\"password\"`\n}\n"
		if got := persistedOf(t, src); len(got) != want {
			t.Errorf("reason of %d chars: %v, want %d finding(s)", n, got, want)
		}
	}
}

func TestAWaiverAlsoClearsTheConfigFieldFinding(t *testing.T) {
	src := "package x\ntype C struct {\n\t// secretscan:waive read from the operator's file, never written back\n\tPassword string `toml:\"password\"`\n}\n"
	gs, _ := ScanGo("x.go", []byte(src))
	if len(gs.Findings) != 0 {
		t.Errorf("%v, want none", gs.Findings)
	}
	// without it the config field is still an input.
	src = "package x\ntype C struct {\n\tPassword string `toml:\"password\"`\n}\n"
	gs, _ = ScanGo("x.go", []byte(src))
	if len(gs.Findings) != 1 || gs.Findings[0].Source != "config-field" {
		t.Errorf("%v, want the config field", gs.Findings)
	}
}

func TestTheGateRefusesAPersistedSecret(t *testing.T) {
	r := Repo{Findings: []Finding{newFinding("persisted", "persisted-field", Plaintext, "password", "a.go", 3)}}
	if len(r.Plaintext()) != 1 {
		t.Error("a persisted plaintext secret must be refused by the gate")
	}
}
