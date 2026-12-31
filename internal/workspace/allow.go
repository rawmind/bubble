package workspace

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const maxAllowedSites = 200

var siteRe = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

func SiteName(site string) (string, error) {
	site = strings.ToLower(site)
	if len(site) > 253 || !siteRe.MatchString(site) {
		return "", fmt.Errorf("%q is not a site name; use a name such as github.com, or *.github.com for everything below it, without https://, a port or a path", site)
	}
	return site, nil
}

func (w *Workspace) readAllow() error {
	node := w.AllowNode
	if node.Kind == yaml.AliasNode {
		node = *node.Alias
	}
	if node.IsZero() {
		return nil
	}
	if node.Kind != yaml.SequenceNode {
		return errors.New("give a list, such as [github.com, registry.npmjs.org]; use [] to block every site, or remove allow: to open them all")
	}
	if len(node.Content) > maxAllowedSites {
		return fmt.Errorf("it lists more than %d sites", maxAllowedSites)
	}
	w.LimitSites = true
	w.Allow = []string{}
	for i, item := range node.Content {
		var site string
		if err := item.Decode(&site); err != nil {
			return fmt.Errorf("item %d is not a site name", i+1)
		}
		site, err := SiteName(site)
		if err != nil {
			return err
		}
		if !slices.Contains(w.Allow, site) {
			w.Allow = append(w.Allow, site)
		}
	}
	return nil
}
