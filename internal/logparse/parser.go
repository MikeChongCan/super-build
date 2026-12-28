package logparse

import (
	"bufio"
	"io"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/MikeChongCan/super-build/internal/model"
)

const (
	MaxErrors       = 20
	MaxWarnings     = 10
	MaxFailingTests = 30
	MaxSlowestTests = 5

	maxMessage  = 1000
	maxTailLine = 400
)

// swiftTestInputs skips the values in quotes: a text can look like a source location.
const swiftTestInputs = `(?: with \d+ arguments? (?:"(?:[^"\\]|\\.)*"|[^"])*?)?`

// swiftTestName is a display name in quotes, or a function name. A raw identifier has
// spaces between backticks.
const swiftTestName = `(?:"(.+?)"|((?:` + "`[^`]+`" + `)?\S+))`

// The symbols at the start of a Swift Testing line, for a regexp class. The second one of each is the
// SF Symbols character. Swift Testing prints it when the SF Symbols app is installed on the Mac:
// swift test with two spaces after it, xcodebuild with one.
const (
	symbolDefault = `◇\x{1007C8}`
	symbolSkip    = `➜\x{10065F}`
	symbolPass    = `✔\x{10105B}`
	symbolKnown   = `━\x{100882}`
	symbolFail    = `✘\x{100884}`
)

var (
	// file:line:col: error|fatal error|warning: message
	// Colors and links for a terminal. The build system swiftbuild writes them to a pipe too.
	reTerminal = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[A-Za-z]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)

	reDiagCol = regexp.MustCompile(`^(.+?):(\d+):(\d+):\s*(fatal error|error|warning):\s*(.+)$`)
	// file:line: error|fatal error|warning: message
	reDiagNoCol = regexp.MustCompile(`^(.+?):(\d+):\s*(fatal error|error|warning):\s*(.+)$`)
	// XCTest assertion: /path/Foo.swift:31: error: -[Suite.Class testBar] : message
	// Linux writes Suite.testName. Every XCTest name starts with "test", and other lines must not match.
	reXCTestAssert = regexp.MustCompile(`^(.+?):(\d+):\s*error:\s*(?:-\[([^\]]+)\s+([^\]]+)\]|([^\s.:']+)\.(test[^\s:']*))\s*:\s*(.+)$`)
	// XCTest case result: Test Case '-[Suite.Class testBar]' passed|failed|skipped (0.412 seconds).
	reXCTestCase = regexp.MustCompile(`Test Case '(?:-\[([^\]]+)\s+([^\]]+)\]|([^\s.:']+)\.(test[^\s:']*))' (passed|failed|skipped) \(([0-9.]+) seconds\)`)
	// XCTest suite summary: Executed 1 test, with 0 failures (0 unexpected) in 0.688 (0.689) seconds
	reXCTestExecuted = regexp.MustCompile(`Executed (\d+) tests?, with (\d+) failures?`)

	// Swift Testing pass/fail/skip/issue lines
	// The formats are those of Event.HumanReadableOutputRecorder in swift-testing. A test
	// with several inputs has "with 2 test cases" and "with 1 argument x → 1" in its lines.
	reSwiftTestingEnd   = regexp.MustCompile(`[` + symbolPass + symbolFail + symbolSkip + symbolKnown + `] +Test ` + swiftTestName + `(?: with \d+ test cases?)? (passed|failed|was cancelled) after ([0-9.]+) seconds`)
	reSwiftTestingSkip  = regexp.MustCompile(`[` + symbolSkip + symbolDefault + `] +Test ` + swiftTestName + ` skipped`)
	reSwiftTestingIssue = regexp.MustCompile(`[` + symbolFail + `] +Test ` + swiftTestName + ` recorded an issue` + swiftTestInputs + ` at ([^:\s]+):(\d+)(?::\d+)?:\s*(.+)$`)
	// An issue without a source location, for example a thrown error.
	reSwiftTestingNoLoc = regexp.MustCompile(`[` + symbolFail + `] +Test ` + swiftTestName + ` recorded an issue` + swiftTestInputs + `: (.+)$`)
	reSwiftTestingRun   = regexp.MustCompile(`[` + symbolPass + symbolFail + `] +Test run with (\d+) tests? in \d+ suites? (passed|failed) after [0-9.]+ seconds(?: with (\d+) issues?)?`)

	// The first and the last line of a test process, for Unfinished.
	reTestRunStart = regexp.MustCompile(`[` + symbolDefault + `] +Test run started\.|Test Suite '(?:All|Selected) tests' started at `)
	reTestRunEnd   = regexp.MustCompile(`[` + symbolPass + symbolFail + symbolKnown + `] +Test run with \d+ tests?\b.* (?:passed|failed) after |Test Suite '(?:All|Selected) tests' (?:passed|failed) at `)

	// Linker / CodeSign / xcodebuild top-level errors
	reUndefSymbols = regexp.MustCompile(`^Undefined symbols(?: for architecture ([^:]+))?:`)
	reLDError      = regexp.MustCompile(`^ld:\s*(warning:\s*)?(.+)$`)
	reClangLD      = regexp.MustCompile(`^clang(?:\+\+)?:\s*error:\s*(.+)$`)
	reCodeSignErr  = regexp.MustCompile(`(?i)(CodeSign error:|Command CodeSign failed|code object is not signed at all|bundle format unrecognized, invalid, or unsuitable)`)
	// Example: …/Package.swift:PACKAGE-TARGET:FooMacros: error: Macro “FooMacros” from package “foo” must be enabled before it can be used
	reNotTrusted = regexp.MustCompile(`error:\s*(.+ must be enabled before it can be used.*)$`)
	reXCBError   = regexp.MustCompile(`^(?:xcodebuild:\s*)?(error|fatal error):\s*(.+)$`)

	// CompilationCacheMetrics (Xcode 27.2+) & per-task cache remarks
	reCacheMetricsSummary = regexp.MustCompile(`^note:\s*(\d+)\s+hits?\s*/\s*(\d+)\s+cacheable tasks?`)
	reCacheRemarkHit      = regexp.MustCompile(`(?i)remark:.*compil(?:e|ation) cache hit`)
	reCacheRemarkMiss     = regexp.MustCompile(`(?i)remark:.*compil(?:e|ation) cache miss`)
)

type diagKey struct {
	file    string
	line    int
	message string
}

// Parser incrementally processes xcodebuild / swift test log lines into bounded
// structured diagnostics, test outcomes, cache metrics, and a rolling tail buffer.
type Parser struct {
	openTestRuns int

	repoRoot       string
	derivedData    string
	remarksEnabled bool
	tailCap        int

	errors        []model.Diagnostic
	errorIndex    map[diagKey]int
	totalErrors   int
	warnings      []model.Diagnostic
	warningIndex  map[diagKey]int
	totalWarnings int

	failingTests      []model.TestFailure
	xctestAsserts     map[string]xcAssert
	xctestAssertOrder []string
	swiftIssues       map[string]xcAssert
	swiftIssueOrder   []string
	timings           []model.TestTiming

	xctest       frameworkCounts
	swiftTesting frameworkCounts

	sawCacheMetricsHeader bool
	hasMetricsSummary     bool
	summaryHits           int
	summaryMisses         int
	remarkHits            int
	remarkMisses          int

	inUndefSymbols bool
	undefArch      string
	undefLines     []string
	hasCodeSignErr bool
	notTrusted     bool

	tailRing  []string
	tailPos   int
	tailCount int
}

type xcAssert struct {
	suite   string
	name    string
	file    string
	rawFile string
	line    int
	message string
}

type frameworkCounts struct {
	passed         int
	failed         int
	skipped        int
	fallbackTotal  int
	fallbackFailed int
}

func (fc frameworkCounts) resolve() (total, passed, failed, skipped int) {
	indTotal := fc.passed + fc.failed + fc.skipped
	if fc.fallbackTotal > indTotal {
		total = fc.fallbackTotal
		failed = fc.failed
		if failed == 0 {
			failed = fc.fallbackFailed
		}
		if failed > total {
			failed = total
		}
		skipped = fc.skipped
		passed = total - failed - skipped
		if passed < 0 {
			passed = 0
		}
		return total, passed, failed, skipped
	}
	return indTotal, fc.passed, fc.failed, fc.skipped
}

type Options struct {
	RepoRoot       string
	DerivedData    string
	RemarksEnabled bool
	TailLines      int
}

func New(opts Options) *Parser {
	tailCap := opts.TailLines
	if tailCap <= 0 {
		tailCap = 40
	}
	return &Parser{
		repoRoot:       opts.RepoRoot,
		derivedData:    opts.DerivedData,
		remarksEnabled: opts.RemarksEnabled,
		tailCap:        tailCap,
		errorIndex:     make(map[diagKey]int),
		warningIndex:   make(map[diagKey]int),
		xctestAsserts:  make(map[string]xcAssert),
		swiftIssues:    make(map[string]xcAssert),
		tailRing:       make([]string, tailCap),
	}
}

// ParseReader streams all lines from r into the parser.
func (p *Parser) ParseReader(r io.Reader) error {
	scanner := bufio.NewScanner(r)
	// Xcode compiler command lines can be very long (100+ KiB).
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		p.FeedLine(scanner.Text())
	}
	return scanner.Err()
}

// FeedLine ingests one raw log line.
func (p *Parser) FeedLine(raw string) {
	line := raw
	if strings.Contains(raw, "\x1b") {
		line = reTerminal.ReplaceAllString(raw, "")
	}
	line = strings.TrimRight(line, "\r")
	p.pushTail(line)
	trimmed := strings.TrimSpace(line)

	// Flush pending undefined symbols block once non-indented line appears.
	if p.inUndefSymbols {
		if strings.HasPrefix(line, "  ") && trimmed != "" {
			if len(p.undefLines) < 6 {
				p.undefLines = append(p.undefLines, trimmed)
			}
			return
		}
		p.flushUndefSymbols()
	}

	if trimmed == "" {
		return
	}
	if reTestRunStart.MatchString(trimmed) {
		p.openTestRuns++
	} else if p.openTestRuns > 0 && reTestRunEnd.MatchString(trimmed) {
		p.openTestRuns--
	}

	// CompilationCacheMetrics section header (Xcode 27.2+).
	if trimmed == "CompilationCacheMetrics" {
		p.sawCacheMetricsHeader = true
		return
	}
	if p.sawCacheMetricsHeader {
		if m := reCacheMetricsSummary.FindStringSubmatch(trimmed); m != nil {
			hits, _ := strconv.Atoi(m[1])
			total, _ := strconv.Atoi(m[2])
			p.hasMetricsSummary = true
			p.summaryHits = hits
			if total >= hits {
				p.summaryMisses = total - hits
			}
			p.sawCacheMetricsHeader = false
			return
		}
		p.sawCacheMetricsHeader = false
	}
	if reCacheRemarkHit.MatchString(trimmed) {
		p.remarkHits++
		return
	}
	if reCacheRemarkMiss.MatchString(trimmed) {
		p.remarkMisses++
		return
	}

	if m := reNotTrusted.FindStringSubmatch(trimmed); m != nil {
		p.notTrusted = true
		p.addError(model.Diagnostic{Message: m[1], Kind: "not_trusted"})
		return
	}

	// 1. XCTest assertion line (must match before generic file:line: error:).
	if m := reXCTestAssert.FindStringSubmatch(line); m != nil {
		lineNum, _ := strconv.Atoi(m[2])
		disp, rawF := UnmapPath(m[1], p.repoRoot, p.derivedData)
		suite, name := m[3]+m[5], m[4]+m[6] // the form of macOS or of Linux
		key := suite + "::" + name
		if _, exists := p.xctestAsserts[key]; !exists {
			p.xctestAssertOrder = append(p.xctestAssertOrder, key)
			p.xctestAsserts[key] = xcAssert{
				suite:   suite,
				name:    name,
				file:    disp,
				rawFile: rawF,
				line:    lineNum,
				message: strings.TrimSpace(m[7]),
			}
		}
		return
	}

	// 2. XCTest test case completion.
	if m := reXCTestCase.FindStringSubmatch(trimmed); m != nil {
		suite, name, status := m[1]+m[3], m[2]+m[4], m[5]
		durSec, _ := strconv.ParseFloat(m[6], 64)
		durMS := int64(math.Round(durSec * 1000))
		p.timings = append(p.timings, model.TestTiming{Suite: suite, Name: name, DurationMS: durMS})
		switch status {
		case "passed":
			p.xctest.passed++
		case "skipped":
			p.xctest.skipped++
		case "failed":
			p.xctest.failed++
			key := suite + "::" + name
			a := p.xctestAsserts[key]
			delete(p.xctestAsserts, key)
			p.addFailingTest(model.TestFailure{
				Suite:      suite,
				Name:       name,
				Framework:  "xctest",
				File:       a.file,
				RawFile:    a.rawFile,
				Line:       a.line,
				DurationMS: durMS,
				Message:    a.message,
			})
		}
		return
	}

	// 3. XCTest suite summary fallback.
	if m := reXCTestExecuted.FindStringSubmatch(trimmed); m != nil {
		tot, _ := strconv.Atoi(m[1])
		fail, _ := strconv.Atoi(m[2])
		if tot > p.xctest.fallbackTotal {
			p.xctest.fallbackTotal = tot
			p.xctest.fallbackFailed = fail
		}
		return
	}

	// 4. Swift Testing issue/pass/fail/skip/run lines.
	if m := reSwiftTestingIssue.FindStringSubmatch(trimmed); m != nil {
		lineNum, _ := strconv.Atoi(m[4])
		disp, rawF := UnmapPath(m[3], p.repoRoot, p.derivedData)
		p.addSwiftIssue(xcAssert{name: firstNonEmpty(m[1], m[2]), file: disp, rawFile: rawF, line: lineNum, message: strings.TrimSpace(m[5])})
		return
	}
	if m := reSwiftTestingNoLoc.FindStringSubmatch(trimmed); m != nil {
		p.addSwiftIssue(xcAssert{name: firstNonEmpty(m[1], m[2]), message: strings.TrimSpace(m[3])})
		return
	}
	if m := reSwiftTestingEnd.FindStringSubmatch(trimmed); m != nil {
		name := firstNonEmpty(m[1], m[2])
		durSec, _ := strconv.ParseFloat(m[4], 64)
		durMS := int64(math.Round(durSec * 1000))
		p.timings = append(p.timings, model.TestTiming{Name: name, DurationMS: durMS})
		switch m[3] {
		case "passed":
			p.swiftTesting.passed++
		case "was cancelled":
			p.swiftTesting.skipped++
		case "failed":
			p.swiftTesting.failed++
			a := p.swiftIssues[name]
			delete(p.swiftIssues, name)
			p.addFailingTest(model.TestFailure{
				Name:       name,
				Framework:  "swift_testing",
				File:       a.file,
				RawFile:    a.rawFile,
				Line:       a.line,
				DurationMS: durMS,
				Message:    a.message,
			})
		}
		return
	}
	if reSwiftTestingSkip.MatchString(trimmed) {
		p.swiftTesting.skipped++
		return
	}
	if m := reSwiftTestingRun.FindStringSubmatch(trimmed); m != nil {
		tot, _ := strconv.Atoi(m[1])
		issues := 0
		if m[3] != "" {
			issues, _ = strconv.Atoi(m[3])
		}
		if m[2] == "failed" && issues == 0 {
			issues = 1
		}
		p.swiftTesting.fallbackTotal += tot
		p.swiftTesting.fallbackFailed += issues
		return
	}

	// 5. Linker undefined symbols block.
	if m := reUndefSymbols.FindStringSubmatch(trimmed); m != nil {
		p.inUndefSymbols = true
		p.undefArch = m[1]
		p.undefLines = nil
		return
	}

	// 6. CodeSign errors.
	if reCodeSignErr.MatchString(trimmed) {
		p.hasCodeSignErr = true
		p.addError(model.Diagnostic{
			Message: trimmed,
			Kind:    "codesign_error",
		})
		return
	}

	// 7. Compiler file:line[:col]: error|warning.
	if m := reDiagCol.FindStringSubmatch(line); m != nil {
		filePart := strings.TrimSpace(m[1])
		if !strings.Contains(filePart, " ") || strings.HasPrefix(filePart, "/") {
			ln, _ := strconv.Atoi(m[2])
			col, _ := strconv.Atoi(m[3])
			sev := m[4]
			msg := strings.TrimSpace(m[5])
			disp, rawF := UnmapPath(filePart, p.repoRoot, p.derivedData)
			if sev == "warning" {
				p.addWarning(model.Diagnostic{File: disp, RawFile: rawF, Line: ln, Column: col, Message: msg, Kind: diagKind(filePart, true)})
			} else {
				p.addError(model.Diagnostic{File: disp, RawFile: rawF, Line: ln, Column: col, Message: msg, Kind: diagKind(filePart, false)})
			}
			return
		}
	}
	if m := reDiagNoCol.FindStringSubmatch(line); m != nil {
		filePart := strings.TrimSpace(m[1])
		if !strings.Contains(filePart, " ") || strings.HasPrefix(filePart, "/") {
			ln, _ := strconv.Atoi(m[2])
			sev := m[3]
			msg := strings.TrimSpace(m[4])
			disp, rawF := UnmapPath(filePart, p.repoRoot, p.derivedData)
			if sev == "warning" {
				p.addWarning(model.Diagnostic{File: disp, RawFile: rawF, Line: ln, Message: msg, Kind: diagKind(filePart, true)})
			} else {
				p.addError(model.Diagnostic{File: disp, RawFile: rawF, Line: ln, Message: msg, Kind: diagKind(filePart, false)})
			}
			return
		}
	}

	// 8. Linker / clang linker errors & warnings.
	if m := reLDError.FindStringSubmatch(trimmed); m != nil {
		if m[1] != "" {
			p.addWarning(model.Diagnostic{Message: strings.TrimSpace(m[2]), Kind: "linker_warning"})
		} else {
			p.addError(model.Diagnostic{Message: strings.TrimSpace(m[2]), Kind: "linker_error"})
		}
		return
	}
	if m := reClangLD.FindStringSubmatch(trimmed); m != nil {
		kind := "clang_error"
		if strings.Contains(strings.ToLower(m[1]), "linker") {
			kind = "linker_error"
		}
		p.addError(model.Diagnostic{Message: strings.TrimSpace(m[1]), Kind: kind})
		return
	}

	// 9. Top-level xcodebuild / swift errors.
	if m := reXCBError.FindStringSubmatch(trimmed); m != nil {
		p.addError(model.Diagnostic{Message: strings.TrimSpace(m[2]), Kind: "xcodebuild_error"})
		return
	}
}

func (p *Parser) flushUndefSymbols() {
	if !p.inUndefSymbols {
		return
	}
	msg := "Undefined symbols"
	if p.undefArch != "" {
		msg += " for architecture " + p.undefArch
	}
	if len(p.undefLines) > 0 {
		msg += ": " + strings.Join(p.undefLines, "; ")
	}
	p.addError(model.Diagnostic{Message: msg, Kind: "linker_error"})
	p.inUndefSymbols = false
	p.undefArch = ""
	p.undefLines = nil
}

func diagKind(file string, warning bool) string {
	ext := strings.ToLower(filepath.Ext(file))
	if ext == ".swift" {
		if warning {
			return "swift_warning"
		}
		return "swift_error"
	}
	if warning {
		return "clang_warning"
	}
	return "clang_error"
}

func (p *Parser) addError(d model.Diagnostic) {
	p.totalErrors++
	key := diagKey{file: d.File, line: d.Line, message: d.Message}
	if idx, ok := p.errorIndex[key]; ok {
		p.errors[idx].Count++
		return
	}
	d.Message = clip(d.Message, maxMessage)
	d.Count = 1
	p.errorIndex[key] = len(p.errors)
	p.errors = append(p.errors, d)
}

func (p *Parser) addWarning(d model.Diagnostic) {
	p.totalWarnings++
	key := diagKey{file: d.File, line: d.Line, message: d.Message}
	if idx, ok := p.warningIndex[key]; ok {
		p.warnings[idx].Count++
		return
	}
	d.Message = clip(d.Message, maxMessage)
	d.Count = 1
	p.warningIndex[key] = len(p.warnings)
	p.warnings = append(p.warnings, d)
}

func (p *Parser) addFailingTest(tf model.TestFailure) {
	tf.Message = clip(tf.Message, maxMessage)
	p.failingTests = append(p.failingTests, tf)
}

func (p *Parser) pushTail(line string) {
	if p.tailCap <= 0 {
		return
	}
	p.tailRing[p.tailPos] = line
	p.tailPos = (p.tailPos + 1) % p.tailCap
	if p.tailCount < p.tailCap {
		p.tailCount++
	}
}

func (p *Parser) tailSnapshot() []string {
	if p.tailCount == 0 {
		return nil
	}
	out := make([]string, 0, p.tailCount)
	start := (p.tailPos - p.tailCount + p.tailCap) % p.tailCap
	for i := 0; i < p.tailCount; i++ {
		out = append(out, clip(p.tailRing[(start+i)%p.tailCap], maxTailLine))
	}
	return out
}

// addSwiftIssue keeps the first issue of a test until the test ends.
func (p *Parser) addSwiftIssue(a xcAssert) {
	if _, exists := p.swiftIssues[a.name]; exists {
		return
	}
	p.swiftIssueOrder = append(p.swiftIssueOrder, a.name)
	p.swiftIssues[a.name] = a
}

// ApplyToResult finalizes parsing and populates result fields.
func (p *Parser) ApplyToResult(res *model.Result, exitCode int) {
	p.flushUndefSymbols()

	// Emit any orphaned XCTest assertion lines (no closing "Test Case ... failed")
	// as both test failures and diagnostic errors.
	for _, key := range p.xctestAssertOrder {
		a, ok := p.xctestAsserts[key]
		if !ok {
			continue
		}
		p.xctest.failed++
		p.addFailingTest(model.TestFailure{
			Suite:     a.suite,
			Name:      a.name,
			Framework: "xctest",
			File:      a.file,
			RawFile:   a.rawFile,
			Line:      a.line,
			Message:   a.message,
		})
		p.addError(model.Diagnostic{
			File:    a.file,
			RawFile: a.rawFile,
			Line:    a.line,
			Message: a.message,
			Kind:    "xctest_error",
		})
	}
	p.xctestAsserts = make(map[string]xcAssert)
	p.xctestAssertOrder = nil

	// Emit any orphaned Swift Testing issue recorded without a closing failed line.
	for _, name := range p.swiftIssueOrder {
		a, ok := p.swiftIssues[name]
		if !ok {
			continue
		}
		p.swiftTesting.failed++
		p.addFailingTest(model.TestFailure{
			Name:      name,
			Framework: "swift_testing",
			File:      a.file,
			RawFile:   a.rawFile,
			Line:      a.line,
			Message:   a.message,
		})
	}
	p.swiftIssues = make(map[string]xcAssert)
	p.swiftIssueOrder = nil

	xcTotal, xcPassed, xcFailed, xcSkipped := p.xctest.resolve()
	stTotal, stPassed, stFailed, stSkipped := p.swiftTesting.resolve()
	testsTotal := xcTotal + stTotal
	testsPassed := xcPassed + stPassed
	testsFailed := xcFailed + stFailed
	testsSkipped := xcSkipped + stSkipped

	sort.Slice(p.timings, func(i, j int) bool {
		if p.timings[i].DurationMS != p.timings[j].DurationMS {
			return p.timings[i].DurationMS > p.timings[j].DurationMS
		}
		if p.timings[i].Suite != p.timings[j].Suite {
			return p.timings[i].Suite < p.timings[j].Suite
		}
		return p.timings[i].Name < p.timings[j].Name
	})
	slowest := p.timings
	if len(slowest) > MaxSlowestTests {
		slowest = slowest[:MaxSlowestTests]
	}

	hits, misses := p.remarkHits, p.remarkMisses
	if p.hasMetricsSummary {
		hits, misses = p.summaryHits, p.summaryMisses
	}
	var hitRatePtr *float64
	if total := hits + misses; total > 0 {
		pct := math.Round((float64(hits)/float64(total))*10000) / 100
		hitRatePtr = &pct
	}

	res.Cache = &model.CacheMetrics{
		RemarksEnabled: p.remarksEnabled,
		Hits:           hits,
		Misses:         misses,
		HitRatePct:     hitRatePtr,
	}
	res.Summary = &model.SummaryInfo{
		ErrorCount:   p.totalErrors,
		WarningCount: p.totalWarnings,
		TestsTotal:   testsTotal,
		TestsPassed:  testsPassed,
		TestsFailed:  testsFailed,
		TestsSkipped: testsSkipped,
	}
	res.Errors, res.Summary.ErrorsOmitted = model.Cap(p.errors, MaxErrors)
	res.Warnings, res.Summary.WarningsOmitted = model.Cap(p.warnings, MaxWarnings)
	res.FailingTests, res.Summary.FailingTestsOmitted = model.Cap(p.failingTests, MaxFailingTests)
	res.SlowestTests = slowest

	if p.hasCodeSignErr {
		res.Hints = append(res.Hints, "Partial *.xctest or bundle CodeSign failure detected: delete the built .app under DerivedData/Build/Products and rebuild.")
	}
	if exitCode != 0 && p.totalErrors == 0 && len(p.failingTests) == 0 {
		res.Tail = p.tailSnapshot()
	}
}

// Unfinished is the number of test runs that started and never said that they ended. The test
// process ended early, for example because the code under test called exit(0).
func (p *Parser) Unfinished() int { return p.openTestRuns }

// NotTrusted reports whether Xcode refused to run a Swift macro or package plugin.
func (p *Parser) NotTrusted() bool { return p.notTrusted }

func clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + " …"
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
