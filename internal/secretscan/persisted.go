package secretscan

import (
	"go/ast"
	"go/token"
	"reflect"
	"strconv"
	"strings"
)

// A secret PERSISTED in plaintext (CWE-312): a struct that is serialized and
// stored, with a string or []byte field named like a secret. The rule the
// fleet holds is "a reference or a sealed value, never the secret": weft kept
// an S3 `secret_access_key` in a json-tagged struct it wrote to etcd.
//
// gosec's G117 ("potential secret exposure through marshaling") reads the
// field name and the tag only. This reads whether the file also STORES what it
// marshals, so a login response that is only sent over the wire is not a
// finding, and it honours a per-field waiver with a stated reason.

// storageTags name a persistence layer: a field carrying one is stored.
var storageTags = []string{"db", "bson", "gorm", "sql", "xorm", "dynamodbav", "datastore", "firestore", "protobuf"}

// serialTags name an encoder only: the field is stored when the file also
// marshals and writes to a store.
var serialTags = []string{"json", "yaml", "toml", "hcl", "msgpack", "cbor"}

var marshalPkgs = map[string]bool{
	"json": true, "yaml": true, "toml": true, "bson": true, "gob": true,
	"msgpack": true, "cbor": true, "xml": true, "hcl": true,
}

// storeSinks are calls that hand bytes to a store. Set, Store and Write are
// absent on purpose: `w.Header().Set` and `sync.Map.Store` are not storage.
var storeSinks = map[string]bool{
	"WriteFile": true, "Save": true, "Put": true, "Persist": true,
	"Insert": true, "InsertOne": true, "PutObject": true,
}

// sealedWords: a name that says the value is not the plain secret.
var sealedWords = map[string]bool{
	"encrypted": true, "sealed": true, "hashed": true, "hash": true,
	"digest": true, "ciphertext": true, "cipher": true, "wrapped": true,
	"bcrypt": true, "redacted": true, "masked": true,
}

// wireSuffixes: a request or response type is a message, not a record.
var wireSuffixes = []string{"Request", "Req", "Response", "Resp", "Args", "Params", "Input", "Body"}

var dslTags = []string{"gorm", "sql", "xorm"}

// WaiverMarker opens a per-field waiver comment: `// secretscan:waive <reason>`.
const WaiverMarker = "secretscan:waive"

// MinWaiverReason is the shortest reason a waiver may carry, the length the
// repo gate's --waive asks for.
const MinWaiverReason = 12

// persistedEvidence: the file marshals something AND hands bytes to a store.
func persistedEvidence(f *ast.File) bool {
	marshals, stores := false, false
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && marshalPkgs[id.Name] &&
			(strings.HasPrefix(sel.Sel.Name, "Marshal") || sel.Sel.Name == "NewEncoder") {
			marshals = true
		}
		if storeSinks[sel.Sel.Name] {
			stores = true
		}
		return true
	})
	return marshals && stores
}

// waiverReason returns the reason of a `secretscan:waive` comment on the field,
// or "" when there is none or the reason is too short to count.
func waiverReason(fld *ast.Field) string {
	for _, g := range []*ast.CommentGroup{fld.Doc, fld.Comment} {
		if g == nil {
			continue
		}
		for _, c := range g.List {
			text := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(c.Text, "//"), "/*"))
			text = strings.TrimSpace(strings.TrimSuffix(text, "*/"))
			if rest, ok := strings.CutPrefix(text, WaiverMarker); ok {
				if r := strings.TrimSpace(rest); len(r) >= MinWaiverReason {
					return r
				}
			}
		}
	}
	return ""
}

// plainBytes: only a string, a *string or a []byte holds the secret itself; a
// named type (a secretsource reference, a sealed box) is the reference.
func plainBytes(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name == "string"
	case *ast.StarExpr:
		return plainBytes(t.X)
	case *ast.ArrayType:
		id, ok := t.Elt.(*ast.Ident)
		return t.Len == nil && ok && id.Name == "byte"
	}
	return false
}

func sealedName(name string) bool {
	for _, w := range Tokens(name) {
		if sealedWords[w] {
			return true
		}
	}
	return false
}

// persistedName returns the name a persisted secret goes by, or "": the tag
// name when it denotes a secret, else the Go name.
func persistedName(fld *ast.Field, tagName string) string {
	for _, cand := range []string{tagName, fld.Names[0].Name} {
		if cand != "" && Classify(cand) == Plaintext && !sealedName(cand) {
			return cand
		}
	}
	return ""
}

// persistedFields finds the stored plaintext secret fields of one file. waived
// lists the lines of fields a reasoned waiver clears.
func persistedFields(fset *token.FileSet, f *ast.File, rel string) (found []Finding, waived map[int]bool) {
	waived = map[int]bool{}
	evidence := persistedEvidence(f)
	visit := func(st *ast.StructType, typeName string) {
		for _, w := range wireSuffixes {
			if strings.HasSuffix(typeName, w) && typeName != "" {
				return
			}
		}
		for _, fld := range st.Fields.List {
			// a reasoned waiver clears every finding on its field, a config
			// input as much as a stored value.
			if waiverReason(fld) != "" {
				waived[fset.Position(fld.Pos()).Line] = true
				continue
			}
			if fld.Tag == nil || len(fld.Names) == 0 || !plainBytes(fld.Type) {
				continue
			}
			raw, _ := strconv.Unquote(fld.Tag.Value)
			tag := reflect.StructTag(raw)
			stored, tagName := false, ""
			for _, k := range append(append([]string{}, storageTags...), serialTags...) {
				v, ok := tag.Lookup(k)
				if !ok {
					continue
				}
				n, _, _ := strings.Cut(v, ",")
				if n == "-" {
					continue // excluded from this encoder
				}
				// gorm, sql and xorm tags are a DSL (`index:idx_x;type:...`), not a name.
				if tagName == "" && !contains(dslTags, k) && k != "protobuf" {
					tagName = n
				}
				// an anonymous struct is a decode target or a one-off message,
				// not a record: only a storage tag makes it one.
				if contains(storageTags, k) || (evidence && typeName != "") {
					stored = true
				}
			}
			if !stored {
				continue
			}
			name := persistedName(fld, tagName)
			if name == "" {
				continue
			}
			line := fset.Position(fld.Pos()).Line
			found = append(found, newFinding("persisted", "persisted-field", Plaintext, name, rel, line))
		}
	}
	seen := map[*ast.StructType]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.TypeSpec:
			if st, ok := x.Type.(*ast.StructType); ok {
				seen[st] = true
				visit(st, x.Name.Name)
			}
		case *ast.StructType:
			if !seen[x] { // an anonymous struct has no name to judge
				visit(x, "")
			}
		}
		return true
	})
	return found, waived
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
