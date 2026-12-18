package main

// clouds.hcl2 / secrets.hcl2: the clouds.yaml / secure.yaml data model written
// in HCL2, plugged into gophercloud's clientconfig through its own extension
// point (ClientOpts.YAMLOpts, a YAMLOptsBuilder), so authentication stays
// clientconfig's.
//
//	cloud "NAME" {
//	  auth_type            = "password"
//	  region_name          = "RegionOne"
//	  interface            = "public"
//	  identity_api_version = 3
//	  auth {
//	    auth_url          = "https://keystone.example/v3"
//	    username          = "u"
//	    project_name      = "p"
//	    user_domain_name  = "Default"
//	  }
//	}
//
// secrets.hcl2 holds `cloud "NAME" { auth { password = "..." } }` blocks, merged
// over clouds.hcl2 by clientconfig exactly as secure.yaml is over clouds.yaml.
// Key names are clouds.yaml's (snake_case). A quoted string is an HCL template:
// write a literal `${` as `$${`. The evaluation context is empty: no variable,
// no function, so no environment or file access from a config file.
//
// Both files are searched where clouds.yaml is: the current directory,
// ~/.config/openstack, /etc/openstack. A cloud defined in both clouds.yaml and
// clouds.hcl2 (or in both secure.yaml and secrets.hcl2) is an error. secrets.hcl2
// is refused when group/world accessible or owned by another user. Errors carry
// file:line:col and the diagnostic summary only: HCL quotes source snippets,
// which for a secrets file would print a secret.
//
// References (read 2026-12-18):
//
//	https://github.com/hashicorp/hcl/blob/main/hclsyntax/spec.md
//	https://docs.openstack.org/os-client-config/latest/user/configuration.html

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gophercloud/utils/v2/openstack/clientconfig"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

const (
	hcl2CloudsName  = "clouds.hcl2"
	hcl2SecretsName = "secrets.hcl2"
	// maxHCL2Bytes bounds what is read from a config file.
	maxHCL2Bytes = 1 << 20
)

// hcl2SearchDirs lists the directories searched, in order (a variable so that
// tests never read the real ~/.config/openstack).
var hcl2SearchDirs = func() []string {
	dirs := []string{}
	if cwd, err := os.Getwd(); err == nil {
		dirs = append(dirs, cwd)
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		dirs = append(dirs, filepath.Join(u.HomeDir, ".config", "openstack"))
	}
	return append(dirs, "/etc/openstack")
}

type hclFile struct {
	Clouds []hclCloud `hcl:"cloud,block"`
}

type hclCloud struct {
	Name               string   `hcl:"name,label"`
	Cloud              *string  `hcl:"cloud"`
	Profile            *string  `hcl:"profile"`
	AuthType           *string  `hcl:"auth_type"`
	RegionName         *string  `hcl:"region_name"`
	EndpointType       *string  `hcl:"endpoint_type"`
	Interface          *string  `hcl:"interface"`
	IdentityAPIVersion *string  `hcl:"identity_api_version"`
	VolumeAPIVersion   *string  `hcl:"volume_api_version"`
	Verify             *bool    `hcl:"verify"`
	CACert             *string  `hcl:"cacert"`
	Cert               *string  `hcl:"cert"`
	Key                *string  `hcl:"key"`
	Auth               *hclAuth `hcl:"auth,block"`

	DeclRange hcl.Range `hcl:",def_range"`
}

type hclAuth struct {
	AuthURL                     *string `hcl:"auth_url"`
	Token                       *string `hcl:"token"`
	Username                    *string `hcl:"username"`
	UserID                      *string `hcl:"user_id"`
	Password                    *string `hcl:"password"`
	ApplicationCredentialID     *string `hcl:"application_credential_id"`
	ApplicationCredentialName   *string `hcl:"application_credential_name"`
	ApplicationCredentialSecret *string `hcl:"application_credential_secret"`
	SystemScope                 *string `hcl:"system_scope"`
	ProjectName                 *string `hcl:"project_name"`
	ProjectID                   *string `hcl:"project_id"`
	UserDomainName              *string `hcl:"user_domain_name"`
	UserDomainID                *string `hcl:"user_domain_id"`
	ProjectDomainName           *string `hcl:"project_domain_name"`
	ProjectDomainID             *string `hcl:"project_domain_id"`
	DomainName                  *string `hcl:"domain_name"`
	DomainID                    *string `hcl:"domain_id"`
	DefaultDomain               *string `hcl:"default_domain"`
	AllowReauth                 *bool   `hcl:"allow_reauth"`
	TrustID                     *string `hcl:"trust_id"`
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (c hclCloud) toCloud() clientconfig.Cloud {
	out := clientconfig.Cloud{
		Cloud: str(c.Cloud), Profile: str(c.Profile),
		AuthType:     clientconfig.AuthType(str(c.AuthType)),
		RegionName:   str(c.RegionName),
		EndpointType: str(c.EndpointType), Interface: str(c.Interface),
		IdentityAPIVersion: str(c.IdentityAPIVersion), VolumeAPIVersion: str(c.VolumeAPIVersion),
		Verify:     c.Verify,
		CACertFile: str(c.CACert), ClientCertFile: str(c.Cert), ClientKeyFile: str(c.Key),
	}
	if a := c.Auth; a != nil {
		out.AuthInfo = &clientconfig.AuthInfo{
			AuthURL: str(a.AuthURL), Token: str(a.Token), Username: str(a.Username),
			UserID: str(a.UserID), Password: str(a.Password),
			ApplicationCredentialID:     str(a.ApplicationCredentialID),
			ApplicationCredentialName:   str(a.ApplicationCredentialName),
			ApplicationCredentialSecret: str(a.ApplicationCredentialSecret),
			SystemScope:                 str(a.SystemScope),
			ProjectName:                 str(a.ProjectName), ProjectID: str(a.ProjectID),
			UserDomainName: str(a.UserDomainName), UserDomainID: str(a.UserDomainID),
			ProjectDomainName: str(a.ProjectDomainName), ProjectDomainID: str(a.ProjectDomainID),
			DomainName: str(a.DomainName), DomainID: str(a.DomainID),
			DefaultDomain: str(a.DefaultDomain), TrustID: str(a.TrustID),
		}
		if a.AllowReauth != nil {
			out.AuthInfo.AllowReauth = *a.AllowReauth
		}
	}
	return out
}

// diagError renders diagnostics as file:line:col: summary, one per line. Detail
// and the source snippet are dropped on purpose: they can quote a value, and in
// secrets.hcl2 a value is a secret (`password = hunter2` makes HCL report the
// unknown variable "hunter2").
func diagError(diags hcl.Diagnostics) error {
	var b strings.Builder
	for _, d := range diags {
		if d.Severity != hcl.DiagError {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		if d.Subject != nil {
			fmt.Fprintf(&b, "%s:%d:%d: ", d.Subject.Filename, d.Subject.Start.Line, d.Subject.Start.Column)
		}
		b.WriteString(d.Summary)
	}
	if b.Len() == 0 {
		return nil
	}
	return errors.New(b.String())
}

// parseHCL2 decodes one file's bytes (name is used in errors only). Unknown
// attributes and blocks, unknown variables and function calls are errors.
func parseHCL2(name string, src []byte) (map[string]clientconfig.Cloud, error) {
	f, diags := hclsyntax.ParseConfig(src, name, hcl.InitialPos)
	if err := diagError(diags); err != nil {
		return nil, err
	}
	var hf hclFile
	if err := diagError(gohcl.DecodeBody(f.Body, nil, &hf)); err != nil {
		return nil, err
	}
	out := make(map[string]clientconfig.Cloud, len(hf.Clouds))
	seen := map[string]hcl.Range{}
	for _, c := range hf.Clouds {
		if prev, ok := seen[c.Name]; ok {
			return nil, fmt.Errorf("%s:%d:%d: cloud %q already defined at line %d", name,
				c.DeclRange.Start.Line, c.DeclRange.Start.Column, c.Name, prev.Start.Line)
		}
		seen[c.Name] = c.DeclRange
		out[c.Name] = c.toCloud()
	}
	return out, nil
}

// findHCL2 returns the first dir/name that exists ("" when none).
func findHCL2(name string) string {
	for _, d := range hcl2SearchDirs() {
		p := filepath.Join(d, name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// Replaceable by tests: the failures they stand for (a handle that cannot be
// stat-ed, a read that fails midway) cannot be provoked on a real file.
var (
	loadYAMLClouds = clientconfig.LoadCloudsYAML
	loadYAMLSecure = clientconfig.LoadSecureCloudsYAML
	statHandle     = func(f *os.File) (os.FileInfo, error) { return f.Stat() }
	readAll        = io.ReadAll
)

// readHCL2 reads a bounded config file; secret additionally enforces the
// ssh-key rule (mode and owner checked on the opened handle).
func readHCL2(path string, secret bool) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := statHandle(f)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	if secret {
		if err := checkSecretFile(path, fi); err != nil {
			return nil, err
		}
	}
	b, err := readAll(io.LimitReader(f, maxHCL2Bytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxHCL2Bytes {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, maxHCL2Bytes)
	}
	return b, nil
}

// loadHCL2 loads one named file from the search path: (nil, "", nil) if absent.
func loadHCL2(name string, secret bool) (map[string]clientconfig.Cloud, string, error) {
	p := findHCL2(name)
	if p == "" {
		return nil, "", nil
	}
	b, err := readHCL2(p, secret)
	if err != nil {
		return nil, p, err
	}
	m, err := parseHCL2(p, b)
	return m, p, err
}

// hcl2Opts is a clientconfig.YAMLOptsBuilder reading clouds.yaml/secure.yaml
// as the default does, plus clouds.hcl2/secrets.hcl2.
type hcl2Opts struct{}

func (hcl2Opts) LoadPublicCloudsYAML() (map[string]clientconfig.Cloud, error) {
	return clientconfig.LoadPublicCloudsYAML()
}

func (hcl2Opts) LoadCloudsYAML() (map[string]clientconfig.Cloud, error) {
	ym, yerr := loadYAMLClouds()
	yamlPath := func() string { p, _, _ := clientconfig.FindAndReadCloudsYAML(); return p }
	return mergeDisjoint(ym, yerr, yamlPath, hcl2CloudsName, false)
}

func (hcl2Opts) LoadSecureCloudsYAML() (map[string]clientconfig.Cloud, error) {
	ym, yerr := loadYAMLSecure() // an absent secure.yaml is not an error
	yamlPath := func() string { p, _, _ := clientconfig.FindAndReadSecureCloudsYAML(); return p }
	return mergeDisjoint(ym, yerr, yamlPath, hcl2SecretsName, true)
}

// mergeDisjoint unions a YAML map with the HCL2 file's, refusing a name in both.
func mergeDisjoint(ym map[string]clientconfig.Cloud, yerr error, yamlPath func() string, hclName string, secret bool) (map[string]clientconfig.Cloud, error) {
	hm, hp, herr := loadHCL2(hclName, secret)
	if herr != nil {
		return nil, herr
	}
	if hp == "" {
		return ym, yerr // no HCL2 file: exactly clientconfig's behaviour
	}
	if yerr != nil && !errors.Is(yerr, os.ErrNotExist) {
		return nil, yerr
	}
	out := make(map[string]clientconfig.Cloud, len(ym)+len(hm))
	for n, c := range ym {
		out[n] = c
	}
	var dups []string
	for n, c := range hm {
		if _, ok := out[n]; ok {
			dups = append(dups, n)
		}
		out[n] = c
	}
	if len(dups) > 0 {
		sort.Strings(dups)
		return nil, fmt.Errorf("cloud %q is defined in both %s and %s: remove one", dups[0], yamlPath(), hp)
	}
	return out, nil
}
