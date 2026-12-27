package workflowtest_test

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

// releaseCommits is GitHub's comparison: the commits of these messages, the oldest first, whose
// hashes are 0000001, 0000002 and so on. A message that starts with "bot " is a machine's, and one
// that starts with "by NAME: " that person's, who has no account at GitHub.
func releaseCommits(t *testing.T, total int, messages ...string) string {
	t.Helper()
	commits := make([]map[string]any, 0, len(messages))
	for i, message := range messages {
		name, author := "Ada Lovelace", map[string]any{"type": "User", "html_url": "https://github.com/User"}
		if text, isBot := strings.CutPrefix(message, "bot "); isBot {
			name, author, message = "pins[bot]", map[string]any{"type": "Bot", "html_url": "https://github.com/Bot"}, text
		}
		if text, isNamed := strings.CutPrefix(message, "by "); isNamed {
			name, message, _ = strings.Cut(text, ": ")
			author = nil
		}
		commits = append(commits, map[string]any{
			"sha": fmt.Sprintf("%07d%033d", i+1, 0), "html_url": fmt.Sprintf("https://github.com/c/%d", i+1),
			"author": author,
			"commit": map[string]any{"message": message, "author": map[string]any{"name": name}},
		})
	}
	data, err := json.Marshal(map[string]any{
		"html_url": "https://github.com/compare", "total_commits": max(total, len(messages)), "commits": commits,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReleaseNotesTellWhatAVersionBrings(t *testing.T) {
	const (
		checks  = " · [Checks passed](https://github.com/run)"
		since   = " since [v1.0.0](https://github.com/o/r/releases/tag/v1.0.0)"
		links   = " · [Compare changes](https://github.com/compare)" + checks
		credits = "\\\nBy [Ada Lovelace](https://github.com/User)"
		by      = credits + "</sub>"
	)
	at := func(i int) string { return fmt.Sprintf("[`%07d`](https://github.com/c/%d)", i, i) }
	fold := func(title, list string) string {
		return "\n\n<details>\n<summary>" + title + "</summary>\n\n" + list + "\n\n</details>"
	}
	first := "The clock " + strings.Repeat("ticks and ", 15) + "stops."
	for _, tt := range []struct {
		name     string
		messages []string
		total    int
		near     string // the component's commits, where it is one's release
		want     string
	}{
		{
			name:     "one change, with its area and reason",
			messages: []string{"fix(engine): wait ten seconds, not four\n\nA busy server\nneeds seven.\n\nMore.\n\nCo-authored-by: Claude <c@example.com>", "docs: spell tea\n\nIt was wrong."},
			want: "### Wait ten seconds, not four\n\nA busy server needs seven.\n\n<sub>**Fix in engine**" + since + " · [Compare changes](https://github.com/compare) · [Fix commit](https://github.com/c/1)" + checks +
				credits + ", assisted by Claude</sub>" + fold("1 maintenance change", "- Spell tea · "+at(2)),
		},
		{
			name:     "one breaking change, first with what it asks for; its commit is the one released",
			messages: []string{"feat!: name the limit in kbit/s\n\nIt was a share.\n\nBREAKING CHANGE: egressBudget.capRatio is now\ncapKbps.\nSigned-off-by: Ada"},
			want: "### ⚠️ Breaking: Name the limit in kbit/s\n\n**When you update:** `egressBudget.capRatio` is now `capKbps`.\n\nIt was a share.\n\n" +
				"<sub>**Breaking change**" + since + links + by,
		},
		{
			name:     "a breaking change by its paragraphs alone, whatever they name or list and whoever signs beside them",
			messages: []string{"fix: change one\n\nReviewed-by: Ada\nBREAKING CHANGE:\n- rename version.txt to build.txt\n- drop\n  milk\n\nThen wait.\nBREAKING-CHANGE: stop.\nReviewed-by: Bob"},
			want: "### ⚠️ Breaking: Change one\n\n**When you update:** Rename `version.txt` to `build.txt` · drop milk Then wait. · stop.\n\n<sub>**Breaking change**" +
				since + links + by,
		},
		{
			name:     "the first sentence of a long reason, and the rest folded",
			messages: []string{"feat: stop the clock\n\nBump cmd/clock/version.txt.\n\n" + first + " Its `hands` rest, and so do we, which is the reason why this paragraph is long.\n\nReplaces: clock.sh -> clock"},
			want: "### Stop the clock\n\n" + first + fold("Technical details", "Its `hands` rest, and so do we, which is the reason why this paragraph is long.") +
				"\n\n<sub>**Feature**" + since + links + by,
		},
		{
			name: "one long sentence, folded whole", messages: []string{"feat: stop the clock\n\n" + first + first + first + " End."},
			want: "### Stop the clock" + fold("Technical details", first+first+first+" End.") + "\n\n<sub>**Feature**" + since + links + by,
		},
		{
			name: "a few changes, each by its kind", messages: []string{"feat: add tea\n\nIt was asked for.", "perf: boil faster"},
			want: "- **Feature:** Add tea · " + at(1) + "\n- **Performance change:** Boil faster · " + at(2) + "\n\n" +
				"<sub>**1 feature · 1 performance change**" + since + links + by,
		},
		{
			name:     "a few changes of one kind, each by its area and with its reason",
			messages: []string{"feat(tea): add tea\n\nIt was asked for:\n- hot", "feat(cup): add cups\n\n- version.txt was read twice\n- hot"},
			want:     "- **cup:** Add cups · " + at(2) + "\\\n  `version.txt` was read twice\n- **tea:** Add tea · " + at(1) + "\\\n  It was asked for.\n\n<sub>**2 features**" + since + links + by,
		},
		{
			name: "breaking changes before the others, each with what is known",
			messages: []string{"feat: add tea", "fix!: drop milk\n\nNobody took it.\n\nIt soured.", "chore: tidy up",
				"feat!: drop sugar\n\nBREAKING CHANGE: remove `sugar:` from .tea/list.yaml"},
			want: "**2 breaking changes · 1 feature**\\\n<sub>4 commits, 1 of them maintenance," + since + links + by +
				"\n\n### ⚠️ Breaking changes\n\n- Drop sugar · " + at(4) + "\\\n  **When you update:** Remove `sugar:` from [`.tea/list.yaml`](https://github.com/o/r/blob/0000004000000000000000000000000000000000/.tea/list.yaml)\n" +
				"- Drop milk · " + at(2) + "\\\n  **The commit gives no upgrade instructions.** Nobody took it. It soured.\n\n### Features\n\n- Add tea · " + at(1) +
				fold("1 maintenance change", "- Tidy up · "+at(3)),
		},
		{
			name: "of many, an example of each busy area that no later change took up again",
			messages: []string{"fix(a): repair the first reader", "fix(b): stop the clock", "fix(c): close files", "fix(d): sort names",
				"fix(a): open doors", "fix(a): repair the first reader again", "fix(b): count hours", "fix: walk", "fix(e): run"},
			want: "**9 fixes**\\\n<sub>9 commits" + since + links + by + "\n\n### Fixes\n\n" +
				"- **a:** Repair the first reader again · " + at(6) + "\n- **b:** Count hours · " + at(7) + "\n- Walk · " + at(8) +
				fold("6 more fixes: a 2, b 1, c 1, 2 in other areas", "- **a**\n  - Open doors · "+at(5)+"\n  - Repair the first reader · "+at(1)+"\n"+
					"- **b:** Stop the clock · "+at(2)+"\n- **c:** Close files · "+at(3)+"\n- **d:** Sort names · "+at(4)+"\n- **e:** Run · "+at(9)),
		},
		{
			name: "a component, apart from the rest of its repository", near: `["0000001000000000000000000000000000000000"]`,
			messages: []string{"feat(tea): add tea", "fix(cup)!: glue cups\n\nCo-Authored-By: Codex <c@example.com>"},
			want: "### Add tea\n\n<sub>**Feature** since [tea/v1.0.0](https://github.com/o/r/releases/tag/tea%2Fv1.0.0) · [Compare the whole repository](https://github.com/compare)" +
				" · [Feature commit](https://github.com/c/1)" + checks + by +
				fold("1 outside tea", "\nOutside tea:\n\n- **cup:** Glue cups · "+at(2)),
		},
		{
			name: "machines' commits in one line, and the newest where GitHub lists no more", total: 300,
			messages: []string{"bot chore(images): pin o/r@0123456789ab [skip ci]", "bot chore(images): pin o/r@1123456789ab [ci skip]", "", "just words"},
			want: "<sub>**Maintenance**" + since + links + credits + " · These are the newest 4 of 300 commits</sub>" + fold("4 maintenance changes", "- Just words · "+at(4)+"\n-  · "+at(3)+"\n"+
				"- 2 automatic commits by [pins&#91;\u200bbot&#93;](https://github.com/Bot): "+at(2)+", "+at(1)),
		},
		{
			name: "a machine's version", messages: []string{"bot fix: pin tea"},
			want: "### Pin tea\n\n<sub>**Fix**" + since + links + "\\\nBy [pins&#91;\u200bbot&#93;](https://github.com/Bot)</sub>",
		},
		{
			name: "text that would be markup, an address, a mention or a list",
			messages: []string{"by A `User`\r\n---\r\a\u202e <i> kubernetes/kubernetes/Pull/1: fix(<b>): a <img src=x> [b](http://evil) see: www.evil.org @ada #1 o/rGH-1 o/r/Issues/1 o/r/discussions/1; *d* a\\ --all=x_y !README.md /etc/x.md\n\n 1. </details> | $x$ :tada: ~~z~~ &lt;" +
				"\n\nCo-Authored-By: www.evil.org <c@example.com>"},
			want: "### A &#60;img src=x&#62; &#91;\u200bb&#93;(http:\u200b//evil) see: www\u200b.evil.org @\u200bada #\u200b1 o/rGH-\u200b1 o/r/Issues/\u200b1 o/r/discussions/\u200b1; &#42;d&#42; a&#92; `--all=x_y` " +
				"&#33;[`README.md`](https://github.com/o/r/blob/0000001000000000000000000000000000000000/README.md) /etc/x.md\n\n" +
				"1&#46; &#60;/details&#62; &#124; \u200b$x\u200b$ :\u200btada: &#126;&#126;z&#126;&#126; &#38;lt;\n\n<sub>**Fix in &#60;b&#62;**" + since + links +
				"\\\nBy A &#96;User&#96; --- &#60;i&#62; kubernetes/kubernetes/Pull/\u200b1, assisted by www\u200b.evil.org</sub>",
		},
		{
			name:     "text that would be a list, a line, a checkbox or a label's end",
			messages: []string{"fix(_a_): - hot", "fix(*b): 1) hot", "fix(`c`): [x] hot", "fix(d): --- hot", "fix(e): + hot"},
			want: "- **e:** &#43; hot · " + at(5) + "\n- **d:** &#45;-- hot · " + at(4) + "\n- **&#96;c&#96;:** &#91;\u200bx&#93; hot · " + at(3) +
				"\n- **&#42;b:** 1&#41; hot · " + at(2) + "\n- **&#95;a&#95;:** &#45; hot · " + at(1) + "\n\n<sub>**5 fixes**" + since + links + by,
		},
		{
			name:     "backticks that enclose no code, and a file's name that would end its link",
			messages: []string{"fix: `<i>` `a) ![s](b.png` `y``z` ```<b>x</b>`"},
			want: "### `<i>` [`a) ![s](b.png`](https://github.com/o/r/blob/0000001000000000000000000000000000000000/a%29%20%21%5Bs%5D%28b.png) &#96;y&#96;&#96;z&#96; &#96;&#96;&#96;&#60;b&#62;x&#60;/b&#62;&#96;\n\n" +
				"<sub>**Fix**" + since + links + by,
		},
		{
			name: "an area that would close the fold that counts it", messages: slices.Repeat([]string{"fix(</summary ></details ><img src=x >): run"}, 9),
			want: "**9 fixes**\\\n<sub>9 commits" + since + links + by + "\n\n### Fixes\n\n- Run · " + at(9) +
				fold("8 more fixes: &#60;/summary &#62;&#60;/details &#62;&#60;img src=x &#62; 8", "- **&#60;/summary &#62;&#60;/details &#62;&#60;img src=x &#62;**\n"+
					"  - Run · "+at(8)+"\n  - Run · "+at(7)+"\n  - Run · "+at(6)+"\n  - Run · "+at(5)+"\n  - Run · "+at(4)+"\n  - Run · "+at(3)+"\n  - Run · "+at(2)+"\n  - Run · "+at(1)),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			near, previous := tt.near, "tea/v1.0.0"
			if near == "" {
				near, previous = "null", "v1.0.0"
			}
			sha := fmt.Sprintf("%07d%033d", len(tt.messages), 0)
			files := t.TempDir() + "/files"
			infratest.WriteText(t, files, `{".tea/list.yaml": true, "README.md": true, "a) ![s](b.png": true}`)
			command := exec.Command("jq", "-r", "-f", infratest.RepoPath(t, "tools", "cmd", "release", "notes.jq"),
				"--arg", "previous", previous, "--argjson", "near", near, "--arg", "sha", sha, "--arg", "home", "https://github.com/o/r",
				"--arg", "run", "https://github.com/run", "--slurpfile", "files", files)
			command.Stdin = strings.NewReader(releaseCommits(t, tt.total, tt.messages...))
			got, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, got)
			}
			if string(got) != tt.want+"\n" {
				t.Errorf("notes:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}
