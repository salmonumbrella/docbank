//go:build memory_acceptance

package acceptance

import (
	"encoding/base64"
	"encoding/json/v2"
	"time"
)

type readerPage struct {
	Observation receipt `json:"observation"`
	Selection   string  `json:"selection"`
	Current     bool    `json:"is_current"`
	Indexing    struct {
		Lexical string `json:"lexical"`
	} `json:"indexing"`
	Offset       int    `json:"offset"`
	Start        int    `json:"start"`
	End          int    `json:"end"`
	SectionStart int    `json:"section_start"`
	SectionEnd   int    `json:"section_end"`
	Next         *int   `json:"next_offset"`
	Complete     bool   `json:"complete"`
	Data         string `json:"data_base64"`
}

// Offset and next_offset are section-relative. The remaining coordinates
// are absolute byte positions, including original CRLFs and partial runes.
func (p readerPage) window(start, end, offset, limit int, section string) bool {
	if end-start != len(section) || offset < 0 || offset > len(section) || limit < 1 {
		return false
	}
	next := min(offset+limit, len(section))
	data, err := base64.StdEncoding.Strict().DecodeString(p.Data)
	return err == nil && string(data) == section[offset:next] &&
		p.Offset == offset && p.SectionStart == start && p.SectionEnd == end &&
		p.Start == start+offset && p.End == start+next &&
		(p.Complete && next == len(section) && p.Next == nil ||
			!p.Complete && next < len(section) && p.Next != nil && *p.Next == next)
}

type readerHistoryItem struct {
	Observation receipt  `json:"observation"`
	Checkpoints []string `json:"checkpoint_times"`
	Candidate   *receipt `json:"same_path_unproven"`
}

type readerHistoryPage struct {
	Items []readerHistoryItem `json:"items"`
	Next  string              `json:"next_cursor"`
}

type readerOutline struct {
	Observation receipt `json:"observation"`
	Total       int     `json:"total"`
	Headings    []struct {
		Title string `json:"title_markdown"`
		Start int    `json:"start"`
		End   int    `json:"end"`
	} `json:"headings"`
	Complete bool `json:"complete"`
}

type readerArgs map[string]any

func readerExact(a receipt) readerArgs {
	return readerArgs{"collection_id": a.CollectionID, "lineage_id": a.LineageID,
		"content_version_id": a.ContentVersionID, "observed_at": a.ObservedAt, "offset": 0, "max_bytes": 65536}
}

func readerCurrent(a receipt) readerArgs {
	return readerArgs{"collection_id": a.CollectionID, "lineage_id": a.LineageID, "offset": 0, "max_bytes": 65536}
}

func readerWaitFailure(raw []byte, exit int, outcome, ref, expected string) bool {
	var reply struct {
		Watch    string `json:"watch"`
		Path     string `json:"path"`
		Outcome  string `json:"outcome"`
		Expected string `json:"expected_sha256"`
		Observed string `json:"observed_sha256"`
		Size     *int64 `json:"observed_size"`
	}
	codes := map[string]int{"source_changed": 4, "source_missing": 3, "unobserved": 5, "timeout": 5, "inaccessible": 1, "unavailable": 3}
	return exit != 0 && codes[outcome] == exit &&
		json.Unmarshal(raw, &reply, json.RejectUnknownMembers(true)) == nil &&
		reply.Outcome == outcome && reply.Watch == "notes" && reply.Path == ref && reply.Expected == digest(expected) &&
		(reply.Observed == "" && reply.Size == nil ||
			outcome == "source_changed" && reply.Observed != reply.Expected && len(reply.Observed) == 64 && reply.Size != nil && *reply.Size >= 0)
}

func (p readerPage) matches(a receipt, selection string) bool {
	if p.Selection != selection {
		return false
	}
	if selection == "historical" {
		if p.Observation != a {
			return false
		}
	} else if !p.Current || !sameLoadVersion(p.Observation, a) {
		return false
	}
	switch p.Indexing.Lexical {
	case "pending", "not_indexed", "partial", "ready":
		return p.Current
	case "not_current":
		return !p.Current
	default:
		return false
	}
}

func (p readerHistoryPage) contains(a receipt) bool {
	for _, row := range p.Items {
		if !sameLoadVersion(row.Observation, a) {
			continue
		}
		if row.Checkpoints != nil && len(row.Checkpoints) == 0 && row.Observation == a {
			return true
		}
		for _, stamp := range row.Checkpoints {
			at, err := time.Parse(time.RFC3339Nano, stamp)
			if err == nil && at.Format(time.RFC3339Nano) == a.ObservedAt {
				return true
			}
		}
	}
	return false
}
