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
		src := "package x\ntype " + n + " struct {\n\tPassword string `json:\"password\"`\n}\n" + store
		if got := persistedOf(t, src); len(got) != 0 {
			t.Errorf("%s: %v, want none", n, got)
		}
		// the same name without the suffix is a record.
		rec := "package x\ntype " + n + "Rec struct {\n\tPassword string `json:\"password\"`\n}\n" + store
		if got := persistedOf(t, rec); len(got) != 1 {
			t.Errorf("%sRec: %v, want one", n, got)
		}
	}
}

// a storage tag makes a record whatever the type is called.
func TestAStorageTagOverridesTheWireSuffix(t *testing.T) {
	src := "package x\ntype VaultInput struct {\n\tToken string `db:\"token\"`\n}\n"
	if got := persistedOf(t, src); len(got) != 1 {
		t.Errorf("%v, want one", got)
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
	src += "type S interface{ Save([]byte) }\nfunc s(st S) {\n\tb, _ := json.Marshal(1)\n\tst.Save(b)\n}\n"
	if got := persistedOf(t, src); len(got) != 1 || got[0] != "token" {
		t.Errorf("%v, want [token]", got)
	}
}

func TestABodyIsAWireMessage(t *testing.T) {
	src := "package x\ntype registerBody struct {\n\tToken string `json:\"token\"`\n}\n" + store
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

const marshalSrc = "\nfunc m(v any) []byte {\n\tb, _ := json.Marshal(v)\n\treturn b\n}\n"

const jsonToken = "package x\nimport \"encoding/json\"\ntype U struct {\n\tToken string `json:\"token\"`\n}\n"

func TestAPoolOrARouterIsNotAStore(t *testing.T) {
	pool := "package x\nimport (\n\t\"encoding/json\"\n\t\"sync\"\n)\nvar bufPool sync.Pool\ntype U struct {\n\tToken string `json:\"token\"`\n}\nfunc m(v any) {\n\tb, _ := json.Marshal(v)\n\tbufPool.Put(b)\n}\n"
	if got := persistedOf(t, pool); len(got) != 0 {
		t.Errorf("sync.Pool.Put: %v, want none", got)
	}
	route := jsonToken + marshalSrc + "func r(m Mux) {\n\tm.Put(\"/x\", nil)\n\tm.Save(\"/y\", nil)\n}\n"
	if got := persistedOf(t, route); len(got) != 0 {
		t.Errorf("router Put: %v, want none", got)
	}
	// a route is still no store when the file does import a storage package.
	routeSQL := strings.Replace(jsonToken, "import \"encoding/json\"", "import (\n\t\"database/sql\"\n\t\"encoding/json\"\n)\nvar _ sql.DB", 1) + marshalSrc + "func r(m Mux) {\n\tm.Put(\"/x\", nil)\n}\n"
	if got := persistedOf(t, routeSQL); len(got) != 0 {
		t.Errorf("route literal with a storage import: %v, want none", got)
	}
}

func TestAStorageImportMakesPutAndSaveASink(t *testing.T) {
	imp := "package x\nimport (\n\t\"database/sql\"\n\t\"encoding/json\"\n)\nvar _ sql.DB\ntype U struct {\n\tToken string `json:\"token\"`\n}\n" + marshalSrc
	for _, call := range []string{"db.Put(b)", "db.Save(b)", "db.Insert(b)", "db.Save()", "db.Put(1, b)"} {
		src := imp + "func s(db D) {\n\t" + call + "\n}\n"
		if got := persistedOf(t, src); len(got) != 1 {
			t.Errorf("%s with database/sql: %v, want one", call, got)
		}
	}
	// a file write is a sink with no import at all; so is an object put.
	for _, call := range []string{"os.WriteFile(\"f\", b, 0o600)", "c.PutObject(b)", "c.InsertOne(b)", "c.Persist(b)"} {
		src := jsonToken + marshalSrc + "func s() {\n\t" + call + "\n}\n"
		if got := persistedOf(t, src); len(got) != 1 {
			t.Errorf("%s: %v, want one", call, got)
		}
	}
}

func TestNewEncoderIsMarshalEvidence(t *testing.T) {
	src := jsonToken + "func s(f F, st S) {\n\terr := json.NewEncoder(f).Encode(1)\n\t_ = err\n\tos.WriteFile(\"x\", nil, 0)\n}\n"
	if got := persistedOf(t, src); len(got) != 1 {
		t.Errorf("NewEncoder + file write: %v, want one", got)
	}
}

func TestEveryNameOfAMultiNameFieldIsJudged(t *testing.T) {
	src := "package x\ntype U struct {\n\tUser, Password string `db:\"x\"`\n\tToken, Secret []byte `db:\"y\"`\n}\n"
	got := persistedOf(t, src)
	if strings.Join(got, ",") != "Password,Secret,Token" {
		t.Errorf("%v, want [Password Secret Token]", got)
	}
}

func TestAHashedColumnWinsOverASecretGoName(t *testing.T) {
	src := "package x\ntype U struct {\n\tPassword string `db:\"password_hash\"`\n\tToken string `json:\"token_encrypted\"`\n}\n" + store
	if got := persistedOf(t, src); len(got) != 0 {
		t.Errorf("%v, want none", got)
	}
}

func TestAProtobufTagIsNotAName(t *testing.T) {
	src := "package x\ntype U struct {\n\tNote string `protobuf:\"password\"`\n}\n"
	if got := persistedOf(t, src); len(got) != 0 {
		t.Errorf("%v, want none: a protobuf tag value is not a field name", got)
	}
}

func TestABlockCommentWaiverIsHonoured(t *testing.T) {
	src := "package x\ntype U struct {\n\t/* secretscan:waive sealed by the KMS wrapper first */\n\tPassword string `db:\"password\"`\n}\n"
	gs, _ := ScanGo("x.go", []byte(src))
	if len(gs.Findings) != 0 || len(gs.Waivers) != 1 || gs.Waivers[0].Reason != "sealed by the KMS wrapper first" {
		t.Errorf("findings %v waivers %+v", gs.Findings, gs.Waivers)
	}
}

func TestAWaiverIsRecordedWithItsFieldAndLine(t *testing.T) {
	src := "package x\ntype U struct {\n\t// secretscan:waive sealed by the KMS wrapper first\n\tPassword string `db:\"password\"`\n}\n"
	gs, _ := ScanGo("x.go", []byte(src))
	if len(gs.Waivers) != 1 {
		t.Fatalf("waivers %+v, want one", gs.Waivers)
	}
	w := gs.Waivers[0]
	if w.File != "x.go" || w.Line != 4 || w.Field != "Password" || w.Reason != "sealed by the KMS wrapper first" {
		t.Errorf("%+v", w)
	}
	// a config-field input waived in source is recorded too, under its tag name.
	cfg := "package x\ntype C struct {\n\tPassword string `toml:\"password\"` // secretscan:waive read from the operator's file only\n}\n"
	gs, _ = ScanGo("x.go", []byte(cfg))
	if len(gs.Findings) != 0 || len(gs.Waivers) != 1 {
		t.Errorf("findings %v waivers %+v", gs.Findings, gs.Waivers)
	}
	// a waiver on a field that is no secret waives nothing and says nothing.
	none := "package x\ntype C struct {\n\t// secretscan:waive nothing secret in this field\n\tName string\n}\n"
	if gs, _ = ScanGo("x.go", []byte(none)); len(gs.Waivers) != 0 {
		t.Errorf("waivers %+v, want none", gs.Waivers)
	}
}

func TestAWaiverClearsExactlyOneName(t *testing.T) {
	src := "package x\ntype U struct {\n\t// secretscan:waive Password is sealed by the KMS wrapper\n\tPassword, Token string `db:\"x\"`\n}\n"
	gs, _ := ScanGo("x.go", []byte(src))
	if len(gs.Waivers) != 1 || gs.Waivers[0].Field != "Password" {
		t.Errorf("waivers %+v, want Password only", gs.Waivers)
	}
	if got := persistedOf(t, src); len(got) != 1 || got[0] != "Token" {
		t.Errorf("%v, want [Token] still refused", got)
	}
}

func TestADeclaredMethodIsTheFilesOwnStore(t *testing.T) {
	src := jsonToken + marshalSrc + "type St struct{}\nfunc (s *St) Save(b []byte) error { return nil }\nfunc s(st *St) {\n\tst.Save(nil)\n}\n"
	if got := persistedOf(t, src); len(got) != 1 {
		t.Errorf("own Save method: %v, want one", got)
	}
	// a plain function named Save is not a method: no store abstraction.
	fn := jsonToken + marshalSrc + "func Save(b []byte) {}\nfunc s(st X) {\n\tst.Save(nil)\n}\n"
	if got := persistedOf(t, fn); len(got) != 0 {
		t.Errorf("plain func Save: %v, want none", got)
	}
}

func TestASharedTagNamesNoSingleName(t *testing.T) {
	src := "package x\ntype U struct {\n\tUser, Note string `db:\"password\"`\n}\n"
	if got := persistedOf(t, src); len(got) != 0 {
		t.Errorf("%v, want none", got)
	}
}

func TestAWaiverOnANonStringFieldIsRecordedUnderItsTagName(t *testing.T) {
	src := "package x\ntype C struct {\n\t// secretscan:waive keys come from the operator's file\n\tKeys []string `toml:\"api_key\"`\n}\n"
	gs, _ := ScanGo("x.go", []byte(src))
	if len(gs.Findings) != 0 || len(gs.Waivers) != 1 || gs.Waivers[0].Field != "api_key" {
		t.Errorf("findings %v waivers %+v", gs.Findings, gs.Waivers)
	}
}
