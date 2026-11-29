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

// storeSinks are calls that hand bytes to a store whatever the file imports.
// Set, Store and Write are absent on purpose: `w.Header().Set` and
// `sync.Map.Store` are not storage.
var storeSinks = map[string]bool{
	"WriteFile": true, "Persist": true, "InsertOne": true, "PutObject": true,
}

// ambiguousSinks are names a router (`m.Put("/x", h)`), a sync.Pool or a cache
// also carry. They count only when the file proves a store is in play: it
// imports a storage package, or it declares the method itself (a Storage
// interface of its own, the weft shape).
var ambiguousSinks = map[string]bool{"Save": true, "Put": true, "Insert": true}

// storagePkgs are the import paths (prefixes) of a persistence layer.
var storagePkgs = []string{
	"database/sql", "go.etcd.io/etcd", "go.etcd.io/bbolt", "github.com/etcd-io/bbolt",
	"github.com/boltdb/bolt", "github.com/dgraph-io/badger", "github.com/redis/go-redis",
	"github.com/go-redis/redis", "github.com/gomodule/redigo", "github.com/jmoiron/sqlx",
	"gorm.io/gorm", "go.mongodb.org/mongo-driver", "github.com/aws/aws-sdk-go",
	"github.com/jackc/pgx", "github.com/hashicorp/consul/api", "k8s.io/client-go",
	"github.com/syndtr/goleveldb", "github.com/cockroachdb/pebble", "github.com/nats-io/nats.go",
	"github.com/rqlite/", "modernc.org/sqlite", "github.com/mattn/go-sqlite3",
}

func importsStorage(f *ast.File) bool {
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		for _, s := range storagePkgs {
			if strings.HasPrefix(p, s) {
				return true
			}
		}
	}
	return false
}

// routeCall: `m.Put("/x", h)` registers a route, it stores nothing.
func routeCall(c *ast.CallExpr) bool {
	if len(c.Args) == 0 {
		return false
	}
	lit, ok := c.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	s, _ := strconv.Unquote(lit.Value)
	return strings.HasPrefix(s, "/")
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
	storage := importsStorage(f)
	declared := map[string]bool{} // methods the file declares: its own store abstraction
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.InterfaceType:
			for _, m := range x.Methods.List {
				for _, nm := range m.Names {
					declared[nm.Name] = true
				}
			}
		case *ast.FuncDecl:
			if x.Recv != nil {
				declared[x.Name.Name] = true
			}
		}
		return true
	})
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
		if storeSinks[sel.Sel.Name] ||
			(ambiguousSinks[sel.Sel.Name] && (storage || declared[sel.Sel.Name]) && !routeCall(c)) {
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
// name when it denotes a secret, else the Go name. A tag name that says the
// value is hashed or encrypted wins over a secret-looking Go name. A shared
// tag of a multi-name field names no single name, so only the Go name counts.
func persistedName(goName, tagName string, sealedTag bool) string {
	if sealedTag {
		return ""
	}
	for _, cand := range []string{tagName, goName} {
		if cand != "" && Classify(cand) == Plaintext && !sealedName(cand) {
			return cand
		}
	}
	return ""
}

// Waiver is a reasoned in-source `secretscan:waive` that cleared one field. It
// is printed by the repo gate, never silent.
type Waiver struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// persistedFields finds the stored plaintext secret fields of one file. waivers
// lists the fields a reasoned waiver cleared, one name each.
func persistedFields(fset *token.FileSet, f *ast.File, rel string) (found []Finding, waivers []Waiver) {
	evidence := persistedEvidence(f)
	visit := func(st *ast.StructType, typeName string) {
		wire := false
		for _, w := range wireSuffixes {
			if strings.HasSuffix(typeName, w) && typeName != "" {
				wire = true
			}
		}
		for _, fld := range st.Fields.List {
			line := fset.Position(fld.Pos()).Line
			stored, tagName, sealedTag := false, "", false
			if fld.Tag != nil && plainBytes(fld.Type) {
				raw, _ := strconv.Unquote(fld.Tag.Value)
				tag := reflect.StructTag(raw)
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
					if !contains(dslTags, k) && k != "protobuf" {
						if tagName == "" {
							tagName = n
						}
						sealedTag = sealedTag || sealedName(n)
					}
					// an anonymous struct is a decode target or a one-off message,
					// and a wire type is a message: only a storage tag makes
					// either a record.
					if contains(storageTags, k) || (evidence && typeName != "" && !wire) {
						stored = true
					}
				}
			}
			// a reasoned waiver clears exactly one name of its field: the first
			// that is secret-named. It clears the field's config input too.
			reason := waiverReason(fld)
			waivedName := ""
			if reason != "" {
				for _, id := range fld.Names {
					if plainBytes(fld.Type) && persistedName(id.Name, tagFor(tagName, len(fld.Names)), sealedTag) != "" {
						waivedName = id.Name
						break
					}
				}
				field := waivedName
				if field == "" {
					field = fieldName(fld)
				}
				if field != "" {
					waivers = append(waivers, Waiver{File: rel, Line: line, Field: field, Reason: reason})
				}
			}
			if !stored {
				continue
			}
			for _, id := range fld.Names {
				if id.Name == waivedName {
					continue
				}
				name := persistedName(id.Name, tagFor(tagName, len(fld.Names)), sealedTag)
				if name == "" {
					continue
				}
				found = append(found, newFinding("persisted", "persisted-field", Plaintext, name, rel, line))
			}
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
	return found, waivers
}

// tagFor: a tag shared by several names says nothing about any one of them.
func tagFor(tagName string, names int) string {
	if names > 1 {
		return ""
	}
	return tagName
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
