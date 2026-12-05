package delivery

import (
	_ "embed"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/pelletier/go-toml/v2"
	"github.com/rrethy/ahocorasick"
)

//go:embed gitleaks.toml
var embeddedSecretRules []byte

type tomlRulesConfig struct {
	Filter string         `toml:"filter"`
	Rules  []tomlRuleSpec `toml:"rules"`
}

type tomlRuleSpec struct {
	ID          string              `toml:"id"`
	Regex       string              `toml:"regex"`
	Path        string              `toml:"path"`
	SecretGroup int                 `toml:"secretGroup"`
	Specificity int                 `toml:"specificity"`
	Keywords    []string            `toml:"keywords"`
	SkipReport  bool                `toml:"skipReport"`
	Filter      string              `toml:"filter"`
	Components  []tomlComponentSpec `toml:"components"`
}

type tomlComponentSpec struct {
	ID       string `toml:"id"`
	Optional bool   `toml:"optional"`
	Within   string `toml:"within"`
}

type compiledComponent struct {
	ruleID   string
	optional bool
	lines    int
	cols     int
}

type compiledRule struct {
	id          string
	regex       *regexp.Regexp
	secretGroup int
	specificity int
	skipReport  bool
	filter      *filterProgram
	components  []compiledComponent
}

type secretFinding struct {
	ruleID      string
	match       string
	secret      string
	startOffset int
	endOffset   int
}

type secretScanner struct {
	globalFilter   *filterProgram
	rules          []*compiledRule
	rulesByID      map[string]*compiledRule
	prefilter      *ahocorasick.Matcher
	keywordRules   map[string][]int
	noKeywordRules []int
}

// Build one scanner from only the embedded rules, never environment,
// repository files, or user allowlists. Scanning is strictly offline and
// ignores inline opt-out comments (gitleaks:allow / betterleaks:allow).
var defaultSecretScanner = sync.OnceValues(func() (*secretScanner, error) {
	return compileSecretScanner(embeddedSecretRules)
})

func compileSecretScanner(raw []byte) (*secretScanner, error) {
	var cfg tomlRulesConfig
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse embedded secret rules: %w", err)
	}
	globalFilter, err := compileFilter(cfg.Filter)
	if err != nil {
		return nil, fmt.Errorf("compile global secret filter: %w", err)
	}

	scanner := &secretScanner{
		globalFilter: globalFilter,
		rulesByID:    make(map[string]*compiledRule, len(cfg.Rules)),
		keywordRules: make(map[string][]int),
	}

	type pendingRule struct {
		rule     *compiledRule
		keywords []string
	}
	pending := make([]pendingRule, 0, len(cfg.Rules))

	for _, spec := range cfg.Rules {
		if spec.ID == "" {
			return nil, fmt.Errorf("secret rule missing id")
		}
		// Tell scans message strings, never file paths; rules gated by a path
		// regex can never match string input.
		if spec.Path != "" || spec.Regex == "" {
			continue
		}
		re, err := regexp.Compile(spec.Regex)
		if err != nil {
			return nil, fmt.Errorf("compile secret rule %q regex: %w", spec.ID, err)
		}
		if spec.SecretGroup < 0 || spec.SecretGroup > re.NumSubexp() {
			return nil, fmt.Errorf("secret rule %q invalid secretGroup %d", spec.ID, spec.SecretGroup)
		}
		fp, err := compileFilter(spec.Filter)
		if err != nil {
			return nil, fmt.Errorf("compile secret rule %q filter: %w", spec.ID, err)
		}
		var comps []compiledComponent
		for _, c := range spec.Components {
			lines, cols, err := parseWithinWindow(c.Within)
			if err != nil {
				return nil, fmt.Errorf("secret rule %q component %q: %w", spec.ID, c.ID, err)
			}
			comps = append(comps, compiledComponent{
				ruleID:   c.ID,
				optional: c.Optional,
				lines:    lines,
				cols:     cols,
			})
		}
		r := &compiledRule{
			id:          spec.ID,
			regex:       re,
			secretGroup: spec.SecretGroup,
			specificity: spec.Specificity,
			skipReport:  spec.SkipReport,
			filter:      fp,
			components:  comps,
		}
		scanner.rulesByID[r.id] = r
		if !r.skipReport {
			pending = append(pending, pendingRule{rule: r, keywords: spec.Keywords})
		}
	}

	sort.SliceStable(pending, func(i, j int) bool {
		return pending[i].rule.specificity > pending[j].rule.specificity
	})

	scanner.rules = make([]*compiledRule, len(pending))
	keywords := make([]string, 0, len(pending)*2)
	for i, p := range pending {
		scanner.rules[i] = p.rule
		if len(p.keywords) == 0 {
			scanner.noKeywordRules = append(scanner.noKeywordRules, i)
			continue
		}
		for _, kw := range p.keywords {
			lower := strings.ToLower(kw)
			if lower == "" {
				continue
			}
			if _, exists := scanner.keywordRules[lower]; !exists {
				keywords = append(keywords, lower)
			}
			scanner.keywordRules[lower] = append(scanner.keywordRules[lower], i)
		}
	}
	if len(keywords) > 0 {
		scanner.prefilter = ahocorasick.CompileStrings(keywords)
	}
	return scanner, nil
}

func parseWithinWindow(spec string) (lines, cols int, err error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return 0, 0, nil
	}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if len(part) < 2 {
			return 0, 0, fmt.Errorf("invalid within %q", spec)
		}
		unit := part[len(part)-1]
		n, err := strconv.Atoi(part[:len(part)-1])
		if err != nil || n < 0 {
			return 0, 0, fmt.Errorf("invalid within %q", spec)
		}
		switch unit {
		case 'L', 'l':
			lines = n
		case 'C', 'c':
			cols = n
		default:
			return 0, 0, fmt.Errorf("invalid within unit in %q", spec)
		}
	}
	return lines, cols, nil
}

func (s *secretScanner) detectString(content string) ([]secretFinding, error) {
	if content == "" {
		return nil, nil
	}
	marked := make([]bool, len(s.rules))
	if s.prefilter != nil {
		lower := strings.ToLower(content)
		for _, m := range s.prefilter.FindAllString(lower) {
			for _, idx := range s.keywordRules[string(m.Word)] {
				marked[idx] = true
			}
		}
	}
	for _, idx := range s.noKeywordRules {
		marked[idx] = true
	}

	var findings []secretFinding
	for i, rule := range s.rules {
		if !marked[i] {
			continue
		}
		ruleFindings, err := s.matchRule(content, rule, false)
		if err != nil {
			return nil, err
		}
		findings = append(findings, ruleFindings...)
	}
	return findings, nil
}

func (s *secretScanner) matchRule(content string, rule *compiledRule, inherited bool) ([]secretFinding, error) {
	matches := rule.regex.FindAllStringSubmatchIndex(content, -1)
	if len(matches) == 0 {
		return nil, nil
	}
	var findings []secretFinding
	for _, m := range matches {
		matchStart, matchEnd := m[0], m[1]
		matchStr := strings.Trim(content[matchStart:matchEnd], "\n")
		secret := matchStr
		if len(m) >= 4 {
			if rule.secretGroup > 0 {
				gi := rule.secretGroup * 2
				if gi+1 >= len(m) || m[gi] < 0 {
					continue
				}
				secret = content[m[gi]:m[gi+1]]
			} else {
				for gi := 2; gi+1 < len(m); gi += 2 {
					if m[gi] >= 0 && m[gi+1] > m[gi] {
						secret = content[m[gi]:m[gi+1]]
						break
					}
				}
			}
		}

		lineStart := 0
		if nl := strings.LastIndexAny(content[:matchStart], "\r\n"); nl >= 0 {
			lineStart = nl + 1
		}
		lineEnd := len(content)
		if nl := strings.IndexAny(content[matchEnd:], "\r\n"); nl >= 0 {
			lineEnd = matchEnd + nl
		}
		fctx := filterContext{
			secret:            secret,
			match:             matchStr,
			line:              content[lineStart:lineEnd],
			fragmentRaw:       content,
			matchStartIdx:     matchStart,
			matchEndIdx:       matchEnd,
			matchLineStartIdx: lineStart,
			matchLineEndIdx:   lineEnd,
		}
		if s.globalFilter != nil {
			skip, err := s.globalFilter.eval(&fctx)
			if err != nil {
				return nil, err
			}
			if skip {
				continue
			}
		}
		if rule.filter != nil {
			skip, err := rule.filter.eval(&fctx)
			if err != nil {
				return nil, err
			}
			if skip {
				continue
			}
		}
		findings = append(findings, secretFinding{
			ruleID:      rule.id,
			match:       matchStr,
			secret:      secret,
			startOffset: matchStart,
			endOffset:   matchStart + len(matchStr),
		})
	}

	if inherited || len(rule.components) == 0 || len(findings) == 0 {
		return findings, nil
	}

	// Evaluate required components and enforce proximity windows.
	var required []compiledComponent
	for _, c := range rule.components {
		if !c.optional {
			required = append(required, c)
		}
	}
	if len(required) == 0 {
		return findings, nil
	}

	compMatches := make(map[string][]secretFinding, len(required))
	for _, c := range required {
		cr, ok := s.rulesByID[c.ruleID]
		if !ok {
			return nil, nil
		}
		cf, err := s.matchRule(content, cr, true)
		if err != nil {
			return nil, err
		}
		if len(cf) == 0 {
			return nil, nil
		}
		compMatches[c.ruleID] = cf
	}

	lineStarts := computeLineStarts(content)
	var kept []secretFinding
	for _, pf := range findings {
		okAll := true
		for _, c := range required {
			matched := false
			for _, cf := range compMatches[c.ruleID] {
				if withinComponentWindow(lineStarts, pf, cf, c.lines, c.cols) {
					matched = true
					break
				}
			}
			if !matched {
				okAll = false
				break
			}
		}
		if okAll {
			kept = append(kept, pf)
		}
	}
	return kept, nil
}

func computeLineStarts(s string) []int {
	starts := []int{0}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func offsetToLineCol(lineStarts []int, offset int) (line, col int) {
	line = sort.Search(len(lineStarts), func(i int) bool { return lineStarts[i] > offset }) - 1
	if line < 0 {
		line = 0
	}
	return line, offset - lineStarts[line]
}

func withinComponentWindow(lineStarts []int, primary, comp secretFinding, maxLines, maxCols int) bool {
	if maxLines == 0 && maxCols == 0 {
		return true
	}
	pStartLine, pStartCol := offsetToLineCol(lineStarts, primary.startOffset)
	pEndLine, pEndCol := offsetToLineCol(lineStarts, primary.endOffset)
	cLine, cCol := offsetToLineCol(lineStarts, comp.startOffset)
	if cLine < pStartLine-maxLines || cLine > pEndLine+maxLines {
		return false
	}
	if pStartLine == pEndLine && maxCols > 0 {
		if cCol < max(pStartCol-maxCols, 0) || cCol >= pEndCol+maxCols {
			return false
		}
	}
	return true
}

// RedactDiagnostic removes detected credentials from user input echoed in errors.
// Unlike message preparation, it neither truncates nor changes diagnostic wording.
func RedactDiagnostic(text string) string {
	message, _, reason := scanSecrets(Message{Body: text}, "redact")
	if reason != "" {
		return "[omitted]"
	}
	return message.Body
}

func scanSecrets(message Message, policy string) (Message, int, string) {
	scanner, err := defaultSecretScanner()
	return scanSecretsWith(scanner, err, message, policy)
}

func scanSecretsWith(scanner *secretScanner, initErr error, message Message, policy string) (Message, int, string) {
	if initErr != nil || scanner == nil {
		return Message{}, 0, "secret_scan_failed"
	}
	fields := []*string{&message.Title, &message.Body, &message.URL}
	// Collect secrets from every field before redacting any: a context rule
	// (such as api_key=...) may match in one field while the bare value repeats
	// in the other.
	var secrets []string
	seen := make(map[string]bool)
	for _, field := range fields {
		findings, err := scanner.detectString(*field)
		if err != nil {
			return Message{}, 0, "secret_scan_failed"
		}
		for _, finding := range findings {
			if policy == "reject" {
				return Message{}, 0, "secret_detected"
			}
			secret := finding.secret
			if secret == "" {
				secret = finding.match
			}
			if seen[secret] {
				continue
			}
			// A finding that cannot be located cannot be redacted.
			if secret == "" || !strings.Contains(*field, secret) {
				return Message{}, 0, "secret_scan_failed"
			}
			seen[secret] = true
			secrets = append(secrets, secret)
		}
	}
	if len(secrets) == 0 {
		return message, 0, ""
	}
	count := 0
	for _, field := range fields {
		// Locate every occurrence and merge overlapping ranges before replacing.
		// This avoids partial redaction when different rules overlap or repeat.
		type span struct{ start, end int }
		var spans []span
		for _, secret := range secrets {
			for offset := 0; offset < len(*field); {
				index := strings.Index((*field)[offset:], secret)
				if index < 0 {
					break
				}
				start := offset + index
				spans = append(spans, span{start, start + len(secret)})
				offset = start + 1
			}
		}
		if len(spans) == 0 {
			continue
		}
		sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
		var merged []span
		for _, s := range spans {
			if len(merged) > 0 && s.start < merged[len(merged)-1].end {
				merged[len(merged)-1].end = max(merged[len(merged)-1].end, s.end)
			} else {
				merged = append(merged, s)
			}
		}
		var out strings.Builder
		end := 0
		for _, s := range merged {
			out.WriteString((*field)[end:s.start])
			out.WriteString("[REDACTED]")
			end = s.end
		}
		out.WriteString((*field)[end:])
		*field = out.String()
		count += len(merged)
	}
	return message, count, ""
}
