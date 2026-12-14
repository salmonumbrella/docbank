package api

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/parser"

	"go.kenn.io/docbank/internal/processing"
)

// A folder has a virtual name but never a fabricated observation. Only an
// authorized child index can stand for that folder in a stored listing.
type okfNavigation struct {
	index    string
	stored   bool
	children map[string]bool
	indexes  map[string]string
	drift    string
}

func prepareOKFNavigation(files []okfFile, folder string) okfNavigation {
	nav := okfNavigation{index: path.Join(folder, "index.md"), children: make(map[string]bool), indexes: make(map[string]string), drift: "unknown"}
	prefix := ""
	if folder != "" {
		prefix = folder + "/"
	}
	for _, f := range files {
		name := f.Ref.Path
		leaf, rest, deep := strings.Cut(strings.TrimPrefix(name, prefix), "/")
		switch {
		case deep:
			dir := prefix + leaf + "/"
			nav.children[dir] = false
			if rest == "index.md" {
				nav.indexes[name] = dir
			}
		case name == nav.index:
			nav.stored = true
		case leaf != "log.md":
			nav.children[name] = false
		}
	}
	return nav
}

func okfNavigationRead(name, index string, synthesize bool) bool {
	if !synthesize {
		return name == index
	}
	return path.Dir(name) == path.Dir(index) && name != index && path.Base(name) != "log.md"
}

func (nav *okfNavigation) finish(r *MemoryOKFReport) {
	if nav.stored {
		r.Origin, r.Drift = "stored", nav.drift
		return
	}
	r.Origin = "synthesized"
	for name := range nav.children {
		r.Paths = append(r.Paths, name)
	}
	slices.Sort(r.Paths)
}

// An introductory title may contain subgroups. Every heading group needs
// entries, either directly or in its subsections. A bare list is not a group.
func validOKFIndex(md processing.MemoryMarkdown) bool {
	var level int
	var listed bool
	for node := md.Root.FirstChild(); node != nil; node = node.NextSibling() {
		switch b := node.(type) {
		case *ast.Heading:
			if level != 0 && b.Level <= level && !listed || len(b.Source()) == 0 {
				return false
			}
			level, listed = b.Level, false
		case *ast.List:
			if level == 0 {
				return false
			}
			for item := b.FirstChild(); item != nil; item = item.NextSibling() {
				if !item.HasChildren() {
					return false
				}
				listed = true
			}
		}
	}
	return listed
}

// P04 intentionally parses blocks only. A bounded inline pass over the same
// body resolves real CommonMark links, including definitions outside lists.
// No destination is ever opened, even to test whether it exists.
func (nav *okfNavigation) compare(ctx context.Context, md processing.MemoryMarkdown) error {
	body := md.Raw[md.BodyStart:]
	// Avoid unbounded inline delimiter work on adversarial index examples.
	if bytes.Count(body, []byte("[")) > 16<<10 {
		return nil
	}
	root := parser.New().Parse(body)
	for top := root.FirstChild(); top != nil; top = top.NextSibling() {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("checking index links: %w", err)
		}
		list, ok := top.(*ast.List)
		if !ok {
			continue
		}
		err := ast.Walk(list, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if err := ctx.Err(); err != nil {
				return ast.WalkStop, err
			}
			if !entering {
				return ast.WalkContinue, nil
			}
			switch n := node.(type) {
			case *ast.Blockquote, *ast.Image:
				return ast.WalkSkipChildren, nil
			case *ast.Link:
				name := okfDestination(nav.index, n.Destination.Value(body))
				if dir, ok := nav.indexes[name]; ok {
					name = dir
				}
				if _, ok := nav.children[name]; ok {
					nav.children[name] = true
				}
			}
			return ast.WalkContinue, nil
		})
		if err != nil {
			return fmt.Errorf("checking index links: %w", err)
		}
	}
	nav.drift = "none_observed"
	for _, listed := range nav.children {
		if !listed {
			nav.drift = "unlisted"
			break
		}
	}
	return ctx.Err()
}

// Resolve once in the bundle namespace. In particular path.Clean on an
// absolute path would silently turn a root escape into a different target.
func okfDestination(source, dest string) string {
	raw, _, _ := strings.Cut(dest, "#")
	if raw == "" || strings.HasPrefix(raw, "//") || strings.ContainsAny(raw, "?:\\\x00") {
		return ""
	}
	relative := !strings.HasPrefix(raw, "/")
	var parts []string
	if relative && path.Dir(source) != "." {
		parts = strings.Split(path.Dir(source), "/")
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(raw, "/"), "/") {
		decoded, err := url.PathUnescape(part)
		if err != nil || !utf8.ValidString(decoded) || strings.ContainsAny(decoded, "/:\\\x00") {
			return ""
		}
		switch decoded {
		case "", ".":
			continue
		case "..":
			if part != ".." || len(parts) == 0 {
				return ""
			}
			parts = parts[:len(parts)-1]
		default:
			parts = append(parts, decoded)
		}
	}
	name := strings.Join(parts, "/")
	if strings.HasSuffix(raw, "/") {
		name += "/"
	}
	return name
}
