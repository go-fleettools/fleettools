package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

var envName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,255}$`)

// envNameOK refuses "." and "..": they are path segments, not names.
func envNameOK(s string) bool { return envName.MatchString(s) && s != "." && s != ".." }

// checkEnvArgs refuses locally, before the token is read.
func checkEnvArgs(name string, o opts) error {
	if !envNameOK(name) {
		return fmt.Errorf("environment name %q: letters, digits, dots, hyphens, underscores", name)
	}
	if len(o.branches) == 0 {
		return errors.New("environment: give at least one --branch (a deployment branch pattern); an environment open to every branch is not created here")
	}
	seen := map[string]bool{}
	for _, b := range o.branches {
		if b == "" || strings.ContainsAny(b, " \t\r\n") {
			return fmt.Errorf("--branch %q: non-empty, no whitespace", b)
		}
		if seen[b] {
			return fmt.Errorf("--branch %q given twice", b)
		}
		seen[b] = true
	}
	return nil
}

// secretsBase is the secrets collection of the repository, or of one environment.
func secretsBase(repoURL, env string) string {
	if env == "" {
		return repoURL + "/actions/secrets"
	}
	return repoURL + "/environments/" + url.PathEscape(env) + "/secrets"
}

type policy struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

func listPolicies(c *http.Client, envURL, tok string) ([]policy, error) {
	_, b, err := do(c, http.MethodGet, envURL+"/deployment-branch-policies?per_page=100", tok, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	got := struct {
		Total    int      `json:"total_count"`
		Policies []policy `json:"branch_policies"`
	}{Total: -1} // -1: a reply without total_count
	if err := json.Unmarshal(b, &got); err != nil || got.Total < 0 {
		return nil, errors.New("branch policies: the reply carried no total_count")
	}
	if got.Total != len(got.Policies) {
		return nil, fmt.Errorf("branch policies: total_count %d but %d listed (more than one page?)", got.Total, len(got.Policies))
	}
	return got.Policies, nil
}

type envState struct {
	Name   string `json:"name"`
	Policy *struct {
		Protected *bool `json:"protected_branches"`
		Custom    *bool `json:"custom_branch_policies"`
	} `json:"deployment_branch_policy"`
}

func (e envState) customOnly() bool {
	return e.Policy != nil && e.Policy.Protected != nil && e.Policy.Custom != nil && !*e.Policy.Protected && *e.Policy.Custom
}

func doEnvironment(out io.Writer, c *http.Client, repoURL, tok string, r repoInfo, o opts, name string) error {
	envURL := repoURL + "/environments/" + url.PathEscape(name)
	want := map[string]bool{}
	for _, b := range o.branches {
		want[b] = true
	}
	if o.dryRun {
		st, _, err := do(c, http.MethodGet, envURL, tok, nil, http.StatusOK, http.StatusNotFound)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "would set environment %s (exists: %t) to custom branch policies %v\n", name, st == http.StatusOK, o.branches)
		return nil
	}
	payload, _ := json.Marshal(map[string]any{
		"deployment_branch_policy": map[string]bool{"protected_branches": false, "custom_branch_policies": true},
	})
	if _, _, err := do(c, http.MethodPut, envURL, tok, payload, http.StatusOK); err != nil {
		return err
	}
	have, err := listPolicies(c, envURL, tok)
	if err != nil {
		return err
	}
	present := map[string]bool{}
	for _, p := range have {
		if want[p.Name] && p.Type == "branch" && !present[p.Name] {
			present[p.Name] = true
			continue
		}
		if _, _, err := do(c, http.MethodDelete, fmt.Sprintf("%s/deployment-branch-policies/%d", envURL, p.ID), tok, nil, http.StatusNoContent); err != nil {
			return err
		}
		fmt.Fprintf(out, "removed policy %s (%s)\n", p.Name, p.Type)
	}
	for _, b := range o.branches {
		if present[b] {
			continue
		}
		body, _ := json.Marshal(map[string]string{"name": b, "type": "branch"})
		if _, _, err := do(c, http.MethodPost, envURL+"/deployment-branch-policies", tok, body, http.StatusOK); err != nil {
			return err
		}
	}

	// Read back: the state the API holds, not the one asked for.
	_, eb, err := do(c, http.MethodGet, envURL, tok, nil, http.StatusOK)
	if err != nil {
		return err
	}
	var got envState
	if err := json.Unmarshal(eb, &got); err != nil {
		return fmt.Errorf("environment read-back: %w", err)
	}
	if !got.customOnly() {
		return fmt.Errorf("environment %s: read back without custom-only branch policies", name)
	}
	pols, err := listPolicies(c, envURL, tok)
	if err != nil {
		return err
	}
	var names []string
	for _, p := range pols {
		if p.Type != "branch" || !want[p.Name] {
			return fmt.Errorf("environment %s: read back unexpected policy %s (%s)", name, p.Name, p.Type)
		}
		names = append(names, p.Name)
	}
	sort.Strings(names)
	if len(names) != len(want) {
		return fmt.Errorf("environment %s: read back policies %v, asked for %v", name, names, o.branches)
	}
	fmt.Fprintf(out, "environment %s on %s: custom_branch_policies=true protected_branches=false, branches %v\n", name, r.FullName, names)
	return nil
}

func listSecretNames(c *http.Client, base, tok string) ([]string, error) {
	var names []string
	for page := 1; ; page++ {
		_, b, err := do(c, http.MethodGet, fmt.Sprintf("%s?per_page=100&page=%d", base, page), tok, nil, http.StatusOK)
		if err != nil {
			return nil, err
		}
		got := struct {
			Total   int `json:"total_count"`
			Secrets []struct {
				Name string `json:"name"`
			} `json:"secrets"`
		}{Total: -1} // -1: a reply without total_count
		if err := json.Unmarshal(b, &got); err != nil || got.Total < 0 {
			return nil, errors.New("secrets list: the reply carried no total_count")
		}
		for _, s := range got.Secrets {
			names = append(names, s.Name)
		}
		if len(got.Secrets) < 100 || len(names) >= got.Total || page >= 50 {
			return names, nil
		}
	}
}

func doSecretDelete(out io.Writer, c *http.Client, repoURL, tok string, r repoInfo, o opts, name string) error {
	base := secretsBase(repoURL, o.env)
	where := r.FullName
	if o.env != "" {
		where += " environment " + o.env
	}
	if o.dryRun {
		fmt.Fprintf(out, "would DELETE secret %s on %s\n", name, where)
		return nil
	}
	if _, _, err := do(c, http.MethodDelete, base+"/"+name, tok, nil, http.StatusNoContent); err != nil {
		return err
	}
	names, err := listSecretNames(c, base, tok)
	if err != nil {
		return fmt.Errorf("deleted (204); could not read the list back: %w", err)
	}
	for _, n := range names {
		if strings.EqualFold(n, name) { // GitHub stores secret names upper-cased
			return fmt.Errorf("deleted (204) but %s still lists %s", where, name)
		}
	}
	fmt.Fprintf(out, "secret %s deleted on %s (204, and the list no longer has it)\n", name, where)
	return nil
}
