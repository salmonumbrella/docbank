//go:build memory_acceptance

package acceptance

import "testing"

func TestReaderWaitContract(t *testing.T) {
	for outcome, exit := range map[string]int{"source_missing": 3, "inaccessible": 1, "timeout": 5, "unobserved": 5, "source_changed": 4} {
		raw := `{"outcome":"` + outcome + `","watch":"notes","path":"test.md","expected_sha256":"` + digest(contentA) + `"`
		if !readerWaitFailure([]byte(raw+"}"), exit, outcome, "test.md", contentA) ||
			readerWaitFailure([]byte(raw+"}"), 0, outcome, "test.md", contentA) ||
			readerWaitFailure([]byte(raw+`,"indexing":{"lexical":"pending"}}`), exit, outcome, "test.md", contentA) ||
			readerWaitFailure([]byte(raw+`,"content_version_id":"forged"}`), exit, outcome, "test.md", contentA) {
			t.Fatal("invalid wait failure classification", outcome)
		}
	}
}

func TestReaderWindowContract(t *testing.T) {
	p := readerPage{Offset: 0, Start: 2, End: 5, SectionStart: 2, SectionEnd: 7, Next: new(3), Data: "QeKY"}
	if !p.window(2, 7, 0, 3, "A☃B") {
		t.Fatal("valid UTF-8 split rejected")
	}
	for _, mutate := range []func(*readerPage){
		func(p *readerPage) { p.Start++ }, func(p *readerPage) { p.SectionStart-- },
		func(p *readerPage) { p.End++ }, func(p *readerPage) { p.Next = new(5) },
		func(p *readerPage) { p.Complete = true }, func(p *readerPage) { p.Data = "QWJj" },
		func(p *readerPage) { p.Data = "???" }, func(p *readerPage) { p.Offset++ },
	} {
		bad := p
		mutate(&bad)
		if bad.window(2, 7, 0, 3, "A☃B") {
			t.Fatal("invalid window accepted")
		}
	}
}

func TestReaderIdentityContract(t *testing.T) {
	a := receipt{CollectionID: "collection", VaultID: "vault", NodeID: 7, LineageID: "lineage", ContentVersionID: "version", Path: note, SHA256: digest(contentA), Size: int64(len(contentA)), ObservedAt: "2026-12-14T01:02:03.000000004Z"}
	b := a
	b.ObservedAt = "2026-12-14T01:02:03.000000005Z"
	page := readerPage{Observation: b, Selection: "current", Current: true}
	page.Indexing.Lexical = "pending"
	if !page.matches(a, "current") {
		t.Fatal("pending indexing hid a current observation")
	}
	page.Selection = "historical"
	if page.matches(a, "historical") {
		t.Fatal("current scan timestamp replaced the historical pin")
	}
	page.Observation = a
	page.Current = false
	page.Indexing.Lexical = "not_current"
	if !page.matches(a, "historical") {
		t.Fatal("valid archived receipt rejected")
	}
	history := readerHistoryPage{Items: []readerHistoryItem{{Observation: b, Checkpoints: []string{a.ObservedAt}}}}
	if !history.contains(a) {
		t.Fatal("history lost the separate checkpoint time")
	}
	for _, mutate := range []func(*receipt){
		func(b *receipt) { b.VaultID = "other" }, func(b *receipt) { b.CollectionID = "other" },
		func(b *receipt) { b.NodeID++ }, func(b *receipt) { b.LineageID = "other" },
		func(b *receipt) { b.Path = "other.md" }, func(b *receipt) { b.ContentVersionID = "other" },
		func(b *receipt) { b.SHA256 = digest(contentB) }, func(b *receipt) { b.Size++ },
	} {
		bad := a
		mutate(&bad)
		if page.matches(bad, "historical") || history.contains(bad) {
			t.Fatal("partial identity matched historical evidence")
		}
	}
}
