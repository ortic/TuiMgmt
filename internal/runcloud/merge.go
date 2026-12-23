package runcloud

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Merge joins the apps that serve the same folder. RunCloud needs an app
// per certificate or group of names, so a project with many domains ends up
// as many apps with one root; in tuimgmt it is one site with all the names.
// Apps of one folder that are served differently (another web root, PHP or
// not, another port) stay apart.
func Merge(apps []App) []App {
	type key struct {
		root, public string
		kind         Stack
		port         int
	}
	groups := map[key][]App{}
	var order []key
	for i, a := range apps {
		k := key{a.Root, a.PublicPath, a.Stack, a.ProxyPort}
		if a.Stack == Hybrid {
			k.kind = Native // both are PHP
		}
		if a.Root == "" || a.User == "" {
			k = key{port: -1 - i} // can't be imported: never joined
		}
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], a)
	}
	var out []App
	for _, k := range order {
		out = append(out, mergeGroup(groups[k]))
	}
	return out
}

// mergeGroup joins apps of one folder. The one with the project's own name
// (APP_URL) leads, else the one called like the folder, else the first.
func mergeGroup(g []App) App {
	if len(g) == 1 {
		return g[0]
	}
	lead := slices.IndexFunc(g, func(a App) bool { return slices.Contains(a.Domains, appURLHost(a.Env["APP_URL"])) })
	if lead < 0 {
		lead = max(0, slices.IndexFunc(g, func(a App) bool { return a.Name == path.Base(a.Root) }))
	}
	m := g[lead]
	m.Domains, m.HTTPS, m.Preview, m.Notes = slices.Clone(m.Domains), slices.Clone(m.HTTPS), slices.Clone(m.Preview), slices.Clone(m.Notes)
	var php []string
	for i, a := range g {
		if i == lead {
			continue
		}
		m.Merged = append(m.Merged, a.Name)
		for _, l := range []struct {
			to   *[]string
			from []string
		}{{&m.Domains, a.Domains}, {&m.HTTPS, a.HTTPS}, {&m.Preview, a.Preview}, {&m.Notes, a.Notes}} {
			for _, x := range l.from {
				*l.to = addOnce(*l.to, x)
			}
		}
		if a.Stack == Hybrid {
			m.Stack = Hybrid
		}
		m.UploadMB, m.MemoryMB = max(m.UploadMB, a.UploadMB), max(m.MemoryMB, a.MemoryMB)
		m.DeployKey = cmp.Or(m.DeployKey, a.DeployKey)
		if a.PHPVersion != m.PHPVersion {
			php = append(php, fmt.Sprintf("%s has PHP %s", a.Name, cmp.Or(a.PHPVersion, "unknown")))
		}
	}
	if len(php) > 0 {
		m.Notes = append(m.Notes, fmt.Sprintf("one site has one PHP version, %s's %s; %s", m.Name, m.PHPVersion, strings.Join(php, ", ")))
	}
	return m
}

// Without leaves out what the user doesn't want to import: whole apps by
// their name, or single domains. An app without a domain left goes too.
func Without(apps []App, skip []string) []App {
	skipped := func(s string) bool { return slices.Contains(skip, s) }
	var out []App
	for _, a := range apps {
		if skipped(a.Name) {
			continue
		}
		had := len(a.Domains)
		a.Domains = slices.DeleteFunc(slices.Clone(a.Domains), skipped)
		a.HTTPS = slices.DeleteFunc(slices.Clone(a.HTTPS), skipped)
		if had > 0 && len(a.Domains) == 0 {
			continue
		}
		out = append(out, a)
	}
	return out
}

// SetSkip adds (or with undo takes away) apps and domains the import leaves
// out. Only before stage: afterwards the sites exist.
func SetSkip(st *State, apps []App, names []string, undo bool) error {
	if st.Phase != "" {
		return fmt.Errorf("the sites are made already (phase %s): change them with tuimgmt site edit --aliases or site rm", st.Phase)
	}
	for _, n := range names {
		if undo {
			i := slices.Index(st.Skip, n)
			if i < 0 {
				return fmt.Errorf("%s isn't left out", n)
			}
			st.Skip = slices.Delete(st.Skip, i, i+1)
			continue
		}
		if !slices.ContainsFunc(apps, func(a App) bool { return a.Name == n || slices.Contains(a.Domains, n) }) {
			return fmt.Errorf("no app or domain %s in RunCloud", n)
		}
		st.Skip = addOnce(st.Skip, n)
	}
	return nil
}
