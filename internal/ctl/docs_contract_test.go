package ctl

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	return root
}

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(raw)
}

func extractH2Section(t *testing.T, doc, heading string) string {
	t.Helper()
	re := regexp.MustCompile(`(?ms)^## ` + regexp.QuoteMeta(heading) + `\n(.*?)(?:^## |\z)`)
	m := re.FindStringSubmatch(doc)
	if len(m) < 2 {
		t.Fatalf("missing '## %s' section", heading)
	}
	return m[1]
}

func TestPluginManifestFrontmatterFencesAndLinks(t *testing.T) {
	root := repoRoot(t)

	var pj map[string]any
	if err := json.Unmarshal([]byte(readRepoFile(t, "plugin.json")), &pj); err != nil {
		t.Fatalf("parse plugin.json: %v", err)
	}
	allowed := map[string]bool{
		"name": true, "displayName": true, "description": true, "version": true,
		"suggestedPrompts": true, "author": true, "homepage": true, "repository": true,
		"logo": true, "disabled": true,
	}
	for k := range pj {
		if !allowed[k] {
			t.Errorf("unexpected plugin.json key %q", k)
		}
	}
	if pj["name"] != "review-panel" {
		t.Errorf("plugin.json name = %v, want review-panel", pj["name"])
	}
	if pj["version"] != "0.2.0" {
		t.Errorf("plugin.json version = %v, want 0.2.0", pj["version"])
	}
	prompts, ok := pj["suggestedPrompts"].([]any)
	if !ok || len(prompts) != 3 {
		t.Errorf("plugin.json suggestedPrompts len = %d, want 3", len(prompts))
	}

	fmRE := regexp.MustCompile(`(?s)^---\n(.*?)\n---\n`)
	for _, skill := range []string{
		"skills/code-review/SKILL.md",
		"skills/doc-review/SKILL.md",
		"skills/fleet/SKILL.md",
		"skills/issue-worker/SKILL.md",
		"skills/pr-reviewer/SKILL.md",
	} {
		txt := readRepoFile(t, skill)
		m := fmRE.FindStringSubmatch(txt)
		if len(m) < 2 {
			t.Fatalf("missing YAML frontmatter in %s", skill)
		}
		if !strings.Contains(m[1], "name:") || !strings.Contains(m[1], "description:") {
			t.Errorf("%s frontmatter missing name or description", skill)
		}
	}

	art := readRepoFile(t, "shared/surfaces/antigravity-artifact.md")
	if !strings.Contains(art, "````markdown") || !strings.Contains(art, "\n````\n") {
		t.Errorf("antigravity-artifact.md missing quad-backtick markdown fences")
	}
	opens := regexp.MustCompile("(?m)^````markdown$").FindAllString(art, -1)
	closes := regexp.MustCompile("(?m)^````$").FindAllString(art, -1)
	if len(opens) < 2 || len(opens) != len(closes) {
		t.Errorf("antigravity-artifact.md fence count mismatch: opens=%d closes=%d", len(opens), len(closes))
	}
	artLines := strings.Split(art, "\n")
	for i, line := range artLines {
		if strings.HasSuffix(strings.TrimSpace(line), "</summary>") {
			if i+1 >= len(artLines) || artLines[i+1] != "" {
				t.Errorf("antigravity-artifact.md line %d: expected blank line after </summary>", i+1)
			}
		}
		if strings.TrimSpace(line) == "</details>" {
			if i == 0 || artLines[i-1] != "" {
				t.Errorf("antigravity-artifact.md line %d: expected blank line before </details>", i+1)
			}
		}
	}

	var mdFiles []string
	for _, single := range []string{"README.md", "AGENTS.md"} {
		mdFiles = append(mdFiles, filepath.Join(root, single))
	}
	for _, dir := range []string{"docs", "skills", "shared", ".agents/skills"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(p, ".md") {
				mdFiles = append(mdFiles, p)
			}
			return nil
		})
	}
	linkRE := regexp.MustCompile(`\[[^\]]+\]\(([^)]+)\)`)
	for _, md := range mdFiles {
		raw, err := os.ReadFile(md)
		if err != nil {
			t.Fatalf("read %s: %v", md, err)
		}
		for _, m := range linkRE.FindAllStringSubmatch(string(raw), -1) {
			target := strings.TrimSpace(m[1])
			if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") ||
				strings.HasPrefix(target, "file://") || strings.HasPrefix(target, "customization://") ||
				strings.HasPrefix(target, "#") {
				continue
			}
			cleanTarget := strings.SplitN(target, "#", 2)[0]
			if cleanTarget == "" {
				continue
			}
			resolved := filepath.Join(filepath.Dir(md), cleanTarget)
			if _, err := os.Stat(resolved); err != nil {
				rel, _ := filepath.Rel(root, md)
				t.Errorf("broken relative link in %s: %s", rel, target)
			}
		}
	}
}

func TestLifecycleDocAndSkillContracts(t *testing.T) {
	lcDoc := readRepoFile(t, "shared/conversation-lifecycle.md")
	for _, tok := range []string{
		"review-panel-ctl lifecycle",
		"$REVIEW_PANEL_CTL_BIN",
		"standalone final tool call",
		"allowlist only `<binary> lifecycle`",
		"👤", "⏳", "❓", "✋", "🔴", "⚠️", "🟡", "💤", "🟢", "✅",
		"waiting", "idle-external",
		"review-panel", "review-panel:manual", "review-panel:auto",
		"--archive-sweep", "--project-id <id>", "ask_question", "❓ Question", "--state clarify", "--state waiting", "published",
		"annotations.tags", "metadata.tags", "no CLI override flag",
	} {
		if !strings.Contains(lcDoc, tok) {
			t.Errorf("shared/conversation-lifecycle.md missing %q", tok)
		}
	}
	if strings.Contains(lcDoc, "never for code/doc `❓ Question` findings") {
		t.Errorf("shared/conversation-lifecycle.md still forbids pausing for Question findings")
	}
	if strings.Contains(lcDoc, "conversation-lifecycle.py") {
		t.Errorf("shared/conversation-lifecycle.md still references conversation-lifecycle.py")
	}
	for _, rawAlert := range []string{"[!CAUTION]", "[!IMPORTANT]", "[!WARNING]", "[!TIP]"} {
		if strings.Contains(lcDoc, rawAlert) {
			t.Errorf("shared/conversation-lifecycle.md unexpectedly contains %q", rawAlert)
		}
	}

	art := readRepoFile(t, "shared/surfaces/antigravity-artifact.md")
	sec := extractH2Section(t, art, "Conversation Lifecycle Sync")
	for _, tok := range []string{
		"conversation-lifecycle.md",
		"review-panel-ctl lifecycle",
		"$REVIEW_PANEL_CTL_BIN",
		"standalone final tool call",
		"clarify",
		"ask_question",
		"--no-auto-archive",
		`[--fallback-title "<safe label>"]`,
		"waiting",
		"💤",
	} {
		if !strings.Contains(sec, tok) {
			t.Errorf("antigravity-artifact.md Conversation Lifecycle Sync missing %q", tok)
		}
	}
	chatReply := extractH2Section(t, art, "Chat Reply Rule")
	for _, tok := range []string{"ask_question", "--state clarify"} {
		if !strings.Contains(chatReply, tok) {
			t.Errorf("antigravity-artifact.md Chat Reply Rule missing %q", tok)
		}
	}
	if strings.Contains(sec, "conversation-lifecycle.py") || strings.Contains(art, "<<'PY'") {
		t.Errorf("antigravity-artifact.md still references Python lifecycle script")
	}
	for _, rawAlert := range []string{"[!CAUTION]", "[!IMPORTANT]", "[!WARNING]", "[!TIP]"} {
		if strings.Contains(sec, rawAlert) {
			t.Errorf("antigravity-artifact.md Conversation Lifecycle Sync unexpectedly contains %q", rawAlert)
		}
	}

	orch := readRepoFile(t, "shared/orchestrator.md")
	step1 := extractH2Section(t, orch, "Step 1: Parse Request & Detect Surface")
	for _, tok := range []string{"Clarification-Pause Protocol", "ask_question", "❓", "conversation-lifecycle.md", "--state running"} {
		if !strings.Contains(step1, tok) {
			t.Errorf("orchestrator.md Step 1 missing %q", tok)
		}
	}
	step6 := extractH2Section(t, orch, "Step 6: Render to Active Surface")
	for _, tok := range []string{"antigravity-artifact.md", "tui-cli.md", "conversation-lifecycle.md", "standalone final tool call", "ask_question", "--state clarify"} {
		if !strings.Contains(step6, tok) {
			t.Errorf("orchestrator.md Step 6 missing %q", tok)
		}
	}
	if !regexp.MustCompile(`(?i)no\b.*conversation title`).MatchString(step6) {
		t.Errorf("orchestrator.md Step 6 missing conversation title rule")
	}
	step7 := extractH2Section(t, orch, "Step 7: Iterate & Optional PR Publishing")
	for _, tok := range []string{"antigravity-artifact.md", "conversation-lifecycle.md", "--state clarify", "Published", "💤", "✅", "standalone final tool call", "stay open for approval/merge"} {
		if !strings.Contains(step7, tok) {
			t.Errorf("orchestrator.md Step 7 missing %q", tok)
		}
	}

	ghPRDoc := readRepoFile(t, "shared/surfaces/github-pr.md")
	step3PR := extractH2Section(t, ghPRDoc, "Step 3: Present Dry-Run Preview (When Required)")
	if !strings.Contains(step3PR, "✋") {
		t.Errorf("github-pr.md Step 3 missing ✋")
	}
	for _, tok := range []string{"ambiguous", "stale", "downgrade"} {
		if !strings.Contains(strings.ToLower(step3PR), tok) {
			t.Errorf("github-pr.md Step 3 missing preview guard %q", tok)
		}
	}
	step4PR := extractH2Section(t, ghPRDoc, "Step 4: Execute Only After Explicit Request or Confirmation")
	for _, tok := range []string{"conversation-lifecycle.md", "--archive-sweep", "Published", "💤", "waiting", "`🟢` (`clean`) for a zero-finding `APPROVE`", "back from `⏳`", "stays open until merged", "standalone final tool call"} {
		if !strings.Contains(step4PR, tok) {
			t.Errorf("github-pr.md Step 4 missing %q", tok)
		}
	}

	reviewerSkill := readRepoFile(t, "skills/pr-reviewer/SKILL.md")
	for _, tok := range []string{"ambiguous", "stale", "downgrade", "zero unresolved findings", "gh pr view <N> --json state,headRefOid,author"} {
		if !strings.Contains(strings.ToLower(reviewerSkill), strings.ToLower(tok)) {
			t.Errorf("skills/pr-reviewer/SKILL.md missing direct-publish guard %q", tok)
		}
	}
	for _, tok := range []string{
		"<REVIEW_PANEL_CTL_BIN> lifecycle",
		"--origin auto",
		"--archive-sweep",
		"--no-auto-archive",
		"approve and squash-merge together",
		"standalone final tool call",
		"ask_question",
		"--state clarify",
		"<clarify|caution|degraded|warning|waiting|approval|clean|done>",
		"💤",
		"waiting",
		"If `pr-review-submit` fails",
		"https://github.com/<owner>/<repo>/blob/<headRefOid>/<path>#L<start>-L<end>",
		"--confirm-interactive",
		"deploy-main",
	} {
		if !strings.Contains(reviewerSkill, tok) {
			t.Errorf("skills/pr-reviewer/SKILL.md missing %q", tok)
		}
	}
	if !strings.Contains(readRepoFile(t, "AGENTS.md"), "review-panel-ctl deploy-main") {
		t.Errorf("AGENTS.md missing review-panel-ctl deploy-main reference")
	}
	for _, banned := range []string{"conversation-lifecycle.py", "--replace-draft", "#discussion_r", "Never trigger `❓` clarification pauses"} {
		if strings.Contains(reviewerSkill, banned) {
			t.Errorf("skills/pr-reviewer/SKILL.md still references %q", banned)
		}
	}
	localReviewerSkill := readRepoFile(t, ".agents/skills/review-panel-pr-reviewer/SKILL.md")
	for _, tok := range []string{
		"skills/pr-reviewer/SKILL.md",
		"~/.gemini/config/plugins/review-panel/skills/pr-reviewer/SKILL.md",
		".review-panel/review-worktrees/pr-<N>",
		"~/.gemini/config/sidecars/review-panel-pr-reviewer/review-panel-ctl",
	} {
		if !strings.Contains(localReviewerSkill, tok) {
			t.Errorf(".agents/skills/review-panel-pr-reviewer/SKILL.md missing %q", tok)
		}
	}
	if !strings.Contains(art, "https://github.com/<owner>/<repo>/blob/<headRefOid>/<path>#L<start>-L<end>") {
		t.Errorf("antigravity-artifact.md missing commit blob link template")
	}

	fleetSkill := readRepoFile(t, "skills/fleet/SKILL.md")
	for _, tok := range []string{
		"fleet status",
		"fleet broadcast",
		"fleet pause",
		"fleet resume",
		"--project",
		"--repo",
		"--group",
		"--dry-run",
		"--until",
		"~/.gemini/config/plugins/review-panel/bin/review-panel-ctl",
		"~/.gemini/config/sidecars/<project>-<role>/review-panel-ctl",
	} {
		if !strings.Contains(fleetSkill, tok) {
			t.Errorf("skills/fleet/SKILL.md missing %q", tok)
		}
	}

	centralWorkerSkill := readRepoFile(t, "skills/issue-worker/SKILL.md")
	for _, tok := range []string{
		"../../shared/issue-worker.md",
		"../../shared/conversation-lifecycle.md",
		"issue-worker.md",
		"--origin manual",
	} {
		if !strings.Contains(centralWorkerSkill, tok) {
			t.Errorf("skills/issue-worker/SKILL.md missing %q", tok)
		}
	}

	sharedWorker := readRepoFile(t, "shared/issue-worker.md")
	for _, tok := range []string{
		"## One-Time GitHub Labels",
		"{{LABEL_NEEDS_HUMAN}}",
		"Do not auto-close",
		`--remove-label "{{LABEL_IN_PROGRESS}}" --remove-label "{{LABEL_APPROVED}}"`,
		`--add-label "{{LABEL_NEEDS_HUMAN}}"`,
		"lifecycle --state done --origin auto",
		"✅",
		"Always invoke `{{GH_BIN}}` directly as the first token",
		"never** chain `cd <worktree> && {{GH_BIN}} ...`",
		"--body-file",
		"Never** pass inline `--body",
	} {
		if !strings.Contains(sharedWorker, tok) {
			t.Errorf("shared/issue-worker.md missing %q", tok)
		}
	}

	workerSkill := readRepoFile(t, ".agents/skills/review-panel-issue-worker/SKILL.md")
	for _, tok := range []string{
		"skills/issue-worker/SKILL.md",
		"~/.gemini/config/plugins/review-panel/skills/issue-worker/SKILL.md",
		"shared/issue-worker.md",
		"~/.gemini/config/sidecars/review-panel-issue-worker/issue-worker.md",
		"./scripts/test.sh && /opt/homebrew/bin/go test ./... && /opt/homebrew/bin/go vet ./...",
		"<!-- review-panel-agent -->",
		"Never** run `./install.sh` or `./scripts/install_automation.sh`",
	} {
		if !strings.Contains(workerSkill, tok) {
			t.Errorf("review-panel-issue-worker/SKILL.md missing %q", tok)
		}
	}

	sharedAudit := readRepoFile(t, "shared/parked-audit.md")
	for _, tok := range []string{
		"Strictly read-only",
		"Nothing to revisit.",
		"{{LABEL_APPROVED}}",
		"{{LABEL_PR_READY}}",
		"{{LABEL_SPEC_READY}}",
		"{{LABEL_PARKED}}",
		"{{STALE_DAYS}}",
		"Newly unblocked",
		"Parked / trigger-checked",
		"Stale & unblocked",
		"Potentially drifted / superseded",
		"lifecycle --state done --origin auto",
	} {
		if !strings.Contains(sharedAudit, tok) {
			t.Errorf("shared/parked-audit.md missing %q", tok)
		}
	}
}

func TestVerdictTaxonomyContract(t *testing.T) {
	root := repoRoot(t)
	for _, dir := range []string{"shared", "skills", ".agents/skills"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
				return nil
			}
			raw, rerr := os.ReadFile(p)
			if rerr != nil {
				t.Fatalf("read %s: %v", p, rerr)
			}
			low := strings.ToLower(string(raw))
			for _, banned := range []string{"approve with nits", "approve with reservations"} {
				if strings.Contains(low, banned) {
					rel, _ := filepath.Rel(root, p)
					t.Errorf("%s contains banned phrase %q", rel, banned)
				}
			}
			return nil
		})
	}
	orch := readRepoFile(t, "shared/orchestrator.md")
	for _, tok := range []string{"`Request changes`", "`Comment`", "`Approve`"} {
		if !strings.Contains(orch, tok) {
			t.Errorf("shared/orchestrator.md missing %q", tok)
		}
	}
	ghPR := readRepoFile(t, "shared/surfaces/github-pr.md")
	for _, tok := range []string{
		"Never combine `APPROVE` with findings or inline comments",
		"`REQUEST_CHANGES`: strictly for merge-blocking `Critical` / `High` defects",
		"`2+` high-confidence `in-diff` `high` findings",
		"`COMMENT` (default):",
		"`APPROVE`: only when the panel is complete and zero unresolved findings or inline comments are attached",
	} {
		if !strings.Contains(ghPR, tok) {
			t.Errorf("shared/surfaces/github-pr.md missing %q", tok)
		}
	}
	reviewerSkill := readRepoFile(t, "skills/pr-reviewer/SKILL.md")
	for _, tok := range []string{
		"### Verdict Selection Criteria",
		"`request-changes` (`REQUEST_CHANGES`):",
		"merge-blocking `Critical` / `High` defects",
		"`2+` high-confidence `in-diff` `high` findings",
		"`comment` (`COMMENT`):",
		"`approve` (`APPROVE`):",
		"zero inline comments are attached",
		"true semantic verdict",
	} {
		if !strings.Contains(reviewerSkill, tok) {
			t.Errorf("skills/pr-reviewer/SKILL.md missing %q", tok)
		}
	}
}
