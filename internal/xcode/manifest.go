package xcode

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A Package.swift is a program. Its result goes into the key of shared host tools only when the
// manifest depends on nothing except its own text and named environment variables. This file proves
// that: it resolves every identifier of the manifest against lists of names that read nothing
// from the Mac. A name or a syntax that it does not know means that there is no proof.

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

var (
	swiftKeywords = words(`_ any as associatedtype break case catch class continue convenience default defer didSet do else enum
		extension fallthrough false fileprivate final for func get guard if in indirect init inout internal is lazy let mutating
		nil nonisolated override private protocol public repeat required rethrows return self Self set some static struct super
		switch throw throws true try typealias var where while willSet`)

	// freeNames are allowed without a dot: types of PackageDescription and the Swift library, and
	// functions. Context and ProcessInfo are not here: only their proven forms are allowed.
	freeNames = words(`
		Package Product Target PluginUsage Platform SupportedPlatform Version Resource Trait LanguageTag
		SwiftSetting CSetting CXXSetting LinkerSetting BuildConfiguration BuildSettingCondition TargetDependencyCondition
		SwiftVersion SwiftLanguageMode CLanguageStandard CXXLanguageStandard SystemPackageProvider
		Any AnyObject Array Bool Character Dictionary Double Int Never Optional Range Set String Substring UInt Void
		KeyValuePairs CaseIterable Comparable CustomStringConvertible Equatable Error Hashable RawRepresentable Sendable
		assert assertionFailure fatalError max min newValue oldValue error precondition preconditionFailure print type zip`)

	// memberNames are allowed after a dot. They are the API of PackageDescription, without the
	// parts of Context that read the folder and the git state, and methods of Swift collections.
	memberNames = words(`
		Capability Condition Dependency Executable IOSVersion Kind Library LibraryType MacCatalystVersion MacOSVersion Plugin
		PluginCapability PluginUsage RegistryRequirement Requirement SourceControlRequirement TVOSVersion TargetType
		VisionOSVersion WatchOSVersion DriverKitVersion CustomPlatformVersion InteroperabilityMode
		all allowNetworkConnections android apt binary binaryTarget branch brew buildTool byName c11 c17 c18 c2x c89 c90 c99
		cLanguageStandard cSettings command condition copy custom cxx03 cxx11 cxx14 cxx17 cxx1z cxx20 cxx2b cxx98
		cxxLanguageStandard cxxSettings debug default defaultIsolation defaultLocalization defaults define dependencies description
		disableWarning docker documentationGeneration driverKit dynamic embedInCode enableExperimentalFeature
		enableUpcomingFeature enableWarning enabledTraits error exact exclude executable executableTarget fileSystem freebsd
		gnu11 gnu17 gnu18 gnu2x gnu89 gnu90 gnu99 gnucxx03 gnucxx11 gnucxx14 gnucxx17 gnucxx1z gnucxx20 gnucxx2b gnucxx98
		headerSearchPath iOS interoperabilityMode isTest kind library linkedFramework linkedLibrary linkerSettings linux local
		macCatalyst macOS macro major minor name none openbsd package packageAccess patch path platforms plugin pluginCapability
		plugins process product products providers publicHeadersPath range regular release requirement resources revision
		sourceCodeFormatting sourceControl sources static strictMemorySafety swiftLanguageMode swiftLanguageModes
		swiftLanguageVersion swiftLanguageVersions swiftSettings system systemLibrary target targets test testTarget trait traits
		treatAllWarnings treatWarning tvOS type unixDomainSocket unsafeFlags upToNextMajor upToNextMinor url version visionOS
		warning wasi watchOS when windows writeToPackageDirectory yum
		append compactMap contains count dropFirst dropLast enumerated filter first firstIndex flatMap forEach hasPrefix hasSuffix
		init insert isEmpty joined keys last lazy lowercased map prefix reduce remove removeAll removeFirst removeLast replacing
		reversed self some sorted split suffix union uppercased values`)
	platformVersion = regexp.MustCompile(`^v[0-9]+(_[0-9]+)*$`)

	// labelNames are the argument labels of these functions. The labels of initializers and
	// methods that use files, like contentsOfFile and atomically, are not here.
	labelNames = words(`
		allowNetworkConnections branch buildMetadataIdentifiers cLanguageStandard cSettings capability checksum condition
		configuration cxxLanguageStandard cxxSettings default defaultLocalization dependencies description enabledTraits exact
		exclude from id intent linkerSettings moduleAliases name package packageAccess path permissions pkgConfig platforms
		plugins prereleaseIdentifiers products providers publicHeadersPath reason resources revision scope sources
		swiftLanguageModes swiftLanguageVersions swiftSettings targets traits type url verb versionString localization ports
		as at by describing in into isSuffix of omittingEmptySubsequences maxSplits repeating separator separatedBy to
		uniqueKeysWithValues where with`)
)

// The patterns below work on the output of scanManifest: all tokens have one space between them.
const (
	tokenList  = `((?:\w+ , )*\w+)`
	envOfTheOS = `(?:Context|ProcessInfo \. processInfo) \. environment`
)

var (
	// envHelper is the function in the manifest of swift-syntax, which is below most macro packages.
	envHelper  = regexp.MustCompile(` func (\w+) \( _ (\w+) : String \) - > Bool \{ (?:return )?` + envOfTheOS + ` \[ (\w+) \] ! = nil \}`)
	envRead    = regexp.MustCompile(`( [^ .]+) ` + envOfTheOS + ` \[ "([0-9]+) \]`)
	envName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	ownModule  = regexp.MustCompile(`( [^ .]+) PackageDescription \. `) // the name after it is checked like any other
	safeImport = regexp.MustCompile(` import (?:PackageDescription|CompilerPluginSupport|Foundation)\b`)
	arrayAdd   = regexp.MustCompile(` \. (append|insert) \( contentsOf :`)
	attribute  = regexp.MustCompile(` @ (?:available \( [^()]* \)|discardableResult|MainActor|Sendable|unknown)`)

	declaration = regexp.MustCompile(` (?:struct|enum|class|protocol|typealias|func|let|var) (\w+)`)
	caseNames   = regexp.MustCompile(` case ` + tokenList)
	tupleNames  = regexp.MustCompile(` (?:let|var|for|case) \( ` + tokenList + ` \)`)
	loopName    = regexp.MustCompile(` for (\w+) in `)
	closureArgs = regexp.MustCompile(` \{ (?:\( ` + tokenList + ` \)|` + tokenList + `) in `)
	funcStart   = regexp.MustCompile(` (?:func \w+ (?:< (\w+)[^()]*> )?|[^ .]+ init |(?:let|var) \w+ : )\(`) // also the names in a tuple type
	parameter   = regexp.MustCompile(`(?:^|,) (?:(\w+) )?(\w+) :`)
)

// manifestInputs returns the environment variables that a manifest reads. unknown is the first
// thing that stops the proof; then names is empty.
func manifestInputs(source string) (names []string, unknown string) {
	text, literals, unknown := scanManifest(source)
	if unknown != "" {
		return nil, unknown
	}
	read := func(index string) bool { // adds the literal with this index as a variable name
		i, err := strconv.Atoi(index)
		if err != nil || !envName.MatchString(literals[i]) {
			return false
		}
		names = append(names, literals[i])
		return true
	}

	for _, m := range envHelper.FindAllStringSubmatch(text, -1) {
		if m[2] != m[3] {
			continue // ProcessInfo stays in the text and is not a known name
		}
		text = strings.Replace(text, m[0], " ;", 1)
		call := regexp.MustCompile(`( [^ .]+) ` + m[1] + ` \( "([0-9]+) \)`)
		text = call.ReplaceAllStringFunc(text, func(s string) string {
			if c := call.FindStringSubmatch(s); read(c[2]) {
				return c[1] + " true"
			}
			return s
		})
	}
	text = envRead.ReplaceAllStringFunc(text, func(s string) string {
		if m := envRead.FindStringSubmatch(s); read(m[2]) {
			return m[1] + " nil"
		}
		return s
	})
	text = safeImport.ReplaceAllString(text, " ;")
	text = ownModule.ReplaceAllString(text, "$1 ")
	text = arrayAdd.ReplaceAllString(text, " . $1 (")
	text = attribute.ReplaceAllString(text, "")

	if unknown = unresolved(text, declared(text)); unknown != "" {
		return nil, unknown
	}
	slices.Sort(names)
	return slices.Compact(names), ""
}

// declared returns all names that the manifest itself defines.
func declared(text string) map[string]bool {
	own := map[string]bool{}
	add := func(list string) {
		for _, n := range strings.Split(list, " , ") {
			own[n] = true
		}
	}
	for _, re := range []*regexp.Regexp{declaration, tupleNames, loopName, closureArgs} {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			for _, group := range m[1:] {
				add(group)
			}
		}
	}
	for _, at := range caseNames.FindAllStringSubmatchIndex(text, -1) {
		if next := text[at[1]:]; !strings.HasPrefix(next, " : ") && !strings.HasPrefix(next, " . ") { // `case x:` is a pattern and defines nothing
			add(text[at[2]:at[3]])
		}
	}
	for _, at := range funcStart.FindAllStringSubmatchIndex(text, -1) {
		if at[2] >= 0 {
			own[text[at[2]:at[3]]] = true
		}
		depth, end := 1, at[1]
		for ; end < len(text) && depth > 0; end++ {
			switch text[end] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		for _, m := range parameter.FindAllStringSubmatch(text[at[1]:end], -1) {
			own[m[1]], own[m[2]] = true, true
		}
	}
	delete(own, "")
	return own
}

// unresolved returns the first token that is not known at its place.
func unresolved(text string, own map[string]bool) string {
	tokens := strings.Fields(text)
	at := func(i int) string {
		if i < 0 || i >= len(tokens) {
			return ""
		}
		return tokens[i]
	}
	isName := func(s string) bool { return s != "" && (s[0] == '_' || isLetter(s[0])) }
	for i, t := range tokens {
		if t == "@" || t == "import" {
			return t + " " + at(i+1)
		}
		if !isName(t) || own[t] || swiftKeywords[t] && at(i-1) != "." {
			continue
		}
		before, after := at(i-1), at(i+1)
		known := freeNames[t]
		switch {
		case before == ".":
			known = memberNames[t] || platformVersion.MatchString(t)
		case (before == "(" || before == ",") && (after == ":" || isName(after) && at(i+2) == ":"):
			known = known || labelNames[t]
		}
		if !known {
			return t
		}
	}
	return ""
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// scanManifest splits Swift source into tokens with one space around each one. Comments are gone.
// A string is the token "N, where N is its index in literals. The code inside \( ) of a string
// stays and follows the string. The conditions of #if are gone, because they depend only on the
// compiler and the platform, and the branches stay.
func scanManifest(source string) (text string, literals []string, unknown string) {
	s := &manifestScanner{src: source}
	s.out.WriteString(" ; ") // so that every pattern can look at the token before it
	s.code(false)
	if s.unknown != "" {
		return "", nil, s.unknown
	}
	return s.out.String(), s.literals, ""
}

type manifestScanner struct {
	src      string
	pos      int
	out      strings.Builder
	literals []string
	unknown  string
}

func (s *manifestScanner) emit(token string) { s.out.WriteString(token + " ") }

func (s *manifestScanner) has(prefix string) bool { return strings.HasPrefix(s.src[s.pos:], prefix) }

// take returns the next bytes while ok is true.
func (s *manifestScanner) take(ok func(c byte) bool) string {
	start := s.pos
	for s.pos < len(s.src) && ok(s.src[s.pos]) {
		s.pos++
	}
	return s.src[start:s.pos]
}

// code reads until the end of the file, or inside a string until the ) that ends the code.
func (s *manifestScanner) code(inString bool) {
	isWord := func(c byte) bool { return isLetter(c) || c == '_' || c >= '0' && c <= '9' }
	notNewline := func(c byte) bool { return c != '\n' }
	depth := 0
	for s.pos < len(s.src) && s.unknown == "" {
		c := s.src[s.pos]
		switch {
		case strings.IndexByte(" \t\r\n`", c) >= 0: // backticks only quote a name
			s.pos++
		case s.has("//"):
			s.take(notNewline)
		case s.has("/*"):
			s.comment()
		case c == '"':
			s.text(0)
		case c == '#':
			hashes := len(s.take(func(c byte) bool { return c == '#' }))
			if s.has(`"`) {
				s.text(hashes)
				continue
			}
			switch word := s.take(isWord); word {
			case "if", "elseif":
				s.take(notNewline)
				s.emit(";")
			case "else", "endif", "error", "warning":
				s.emit(";")
			default:
				s.unknown = "#" + word
			}
		case c >= '0' && c <= '9':
			number := s.take(isWord)
			if s.pos+1 < len(s.src) && s.src[s.pos] == '.' && s.src[s.pos+1] >= '0' && s.src[s.pos+1] <= '9' {
				s.pos++
				number += "." + s.take(isWord)
			}
			s.emit(number)
		case c == '$':
			s.pos++
			s.emit("$" + s.take(isWord))
		case isWord(c):
			s.emit(s.take(isWord))
		case s.has(".."):
			s.emit(s.take(func(c byte) bool { return c == '.' || c == '<' }))
		case strings.IndexByte("{}()[],.:;=+-*<>!?&|%@", c) >= 0:
			if c == '(' {
				depth++
			} else if c == ')' {
				if depth--; depth < 0 && inString {
					return
				}
			}
			s.pos++
			s.emit(string(c))
		default: // for example a regular expression or a letter that is not ASCII
			s.unknown = "the character " + strconv.QuoteRune([]rune(s.src[s.pos:])[0])
		}
	}
	if inString && s.unknown == "" {
		s.unknown = "a string without an end"
	}
}

func (s *manifestScanner) comment() {
	depth := 0
	for s.pos < len(s.src) {
		switch {
		case s.has("/*"):
			depth++
			s.pos += 2
		case s.has("*/"):
			s.pos += 2
			if depth--; depth == 0 {
				return
			}
		default:
			s.pos++
		}
	}
	s.unknown = "a comment without an end"
}

// text reads a string. A raw string has the same number of # before and after it.
func (s *manifestScanner) text(hashes int) {
	quote, marks := `"`, strings.Repeat("#", hashes)
	if s.has(`"""`) {
		quote = `"""`
	}
	s.pos += len(quote)
	index := len(s.literals)
	s.literals = append(s.literals, "")
	s.emit(`"` + strconv.Itoa(index))
	start, plain := s.pos, true
	for s.pos < len(s.src) && s.unknown == "" {
		switch {
		case s.has(quote + marks):
			if plain {
				s.literals[index] = s.src[start:s.pos]
			}
			s.pos += len(quote + marks)
			return
		case s.has(`\` + marks + "("):
			plain = false
			s.pos += len(`\` + marks + "(")
			s.emit("(")
			s.code(true)
			s.pos++ // the )
			s.emit(")")
		case s.has(`\` + marks):
			plain = false
			s.pos += len(`\`+marks) + 1
		case s.src[s.pos] == '\n' && quote == `"`:
			s.unknown = "a string without an end"
		default:
			s.pos++
		}
	}
	if s.unknown == "" {
		s.unknown = "a string without an end"
	}
}
