package settings

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

var envSelectors = map[string]bool{
	"Getenv": true, "LookupEnv": true, "Environ": true, "Setenv": true,
	"Unsetenv": true, "Clearenv": true, "ExpandEnv": true,
}

var durationNames = map[string]bool{
	"Millisecond": true, "Second": true, "Minute": true, "Hour": true,
}

// CheckModule fails when core code reads the environment outside internal/bootstrap
// or places an unproven numeric configuration literal outside the settings registry.
// It is a conservative source heuristic, not acceptance of AC-030. Arithmetic and the
// enumerated fixed-site functions are allowed. A number that is not today's default is
// still reported.
func CheckModule(root string) error {
	var msgs []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// These exact module-relative packages belong to the separate
			// supervisor executable, the separate marketplace and scanner services,
			// the AC-016 load-test client or the module stack run's test packer, not the core
			// checked by AC-030.
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			// msgraphfake and googlefake are test fakes of Microsoft's and Google's servers
			// that only tests import.
			if rel == filepath.Join("internal", "calsync", "msgraph", "msgraphfake") || rel == filepath.Join("internal", "calsync", "google", "googlefake") {
				return filepath.SkipDir
			}
			if rel == "marketplace" || rel == filepath.Join("cmd", "supervisor") || rel == filepath.Join("internal", "supervisor") || rel == filepath.Join("tests", "update", "loadgen") || rel == filepath.Join("tests", "e2e", "modpack") {
				return filepath.SkipDir
			}
			switch d.Name() {
			case ".git", "vendor", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		msgs = append(msgs, ScanSource(path, string(src))...)
		return nil
	})
	if err != nil {
		return err
	}
	if len(msgs) > 0 {
		return fmt.Errorf("settings check failed:\n%s", strings.Join(msgs, "\n"))
	}
	return nil
}

// ScanSource applies the AC-030 rules to one Go file.
func ScanSource(path, src string) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return []string{path + ": " + err.Error()}
	}
	var out []string
	aliases := importAliases(file)
	for _, imp := range file.Imports {
		if imp.Name == nil || imp.Name.Name != "." {
			continue
		}
		pkg, err := strconv.Unquote(imp.Path.Value)
		if err == nil && (pkg == "os" || pkg == "syscall") && !envAllowed(path) {
			pos := fset.Position(imp.Pos())
			out = append(out, fmt.Sprintf("%s:%d: dot-import of %s can hide an environment read", pos.Filename, pos.Line, pkg))
		}
	}
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			return false
		}
		out = append(out, violations(path, fset, n, stack, aliases)...)
		stack = append(stack, n)
		return true
	})
	return out
}

func violations(path string, fset *token.FileSet, n ast.Node, ancestors []ast.Node, aliases map[string]string) []string {
	var out []string
	if sel, ok := n.(*ast.SelectorExpr); ok {
		ident, ok := sel.X.(*ast.Ident)
		if ok && envSelectors[sel.Sel.Name] && isEnvPackage(ident.Name, aliases) && !envAllowed(path) {
			pos := fset.Position(sel.Pos())
			out = append(out, fmt.Sprintf("%s:%d: environment read %s.%s", pos.Filename, pos.Line, ident.Name, sel.Sel.Name))
		}
		if ok && durationNames[sel.Sel.Name] && isTimePackage(ident.Name, aliases) && !defaultFile(path) && !fixedSite(path, enclosingFunc(ancestors)) {
			pos := fset.Position(sel.Pos())
			out = append(out, fmt.Sprintf("%s:%d: tunable duration %s.%s is not in the settings registry", pos.Filename, pos.Line, ident.Name, sel.Sel.Name))
		}
	}
	if call, ok := n.(*ast.CallExpr); ok {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if ok && sel.Sel.Name == "ParseDuration" && !defaultFile(path) && !fixedSite(path, enclosingFunc(ancestors)) && oneBasicArg(call.Args) {
			if ident, ok := sel.X.(*ast.Ident); ok && isTimePackage(ident.Name, aliases) {
				pos := fset.Position(call.Pos())
				out = append(out, fmt.Sprintf("%s:%d: tunable duration literal is not in the settings registry", pos.Filename, pos.Line))
			}
		}
	}
	if lit, ok := n.(*ast.BasicLit); ok && !defaultFile(path) {
		if lit.Kind == token.STRING {
			val, err := strconv.Unquote(lit.Value)
			if err == nil && anchored(val) {
				pos := fset.Position(lit.Pos())
				out = append(out, fmt.Sprintf("%s:%d: tunable %q belongs in the settings registry", pos.Filename, pos.Line, val))
			}
		}
		if lit.Kind == token.INT && hardCodedNumber(path, lit, ancestors, aliases) {
			pos := fset.Position(lit.Pos())
			out = append(out, fmt.Sprintf("%s:%d: tunable number %s is a configuration literal outside the settings registry", pos.Filename, pos.Line, lit.Value))
		}
	}
	return out
}

func hardCodedNumber(path string, lit *ast.BasicLit, ancestors []ast.Node, aliases map[string]string) bool {
	if _, err := strconv.ParseInt(lit.Value, 0, 64); err != nil {
		return false
	}
	if !configUse(lit, ancestors, aliases) {
		return false
	}
	if idiom(lit, ancestors) || fixedSite(path, enclosingFunc(ancestors)) || validationBound(path, lit, ancestors) {
		return false
	}
	return true
}

// configUse is a position where a numeric literal configures behavior, whatever its value.
// Parentheses and unary plus are transparent. Arithmetic, shifts, and a leading minus are
// fixed calculations, not configuration.
func configUse(lit *ast.BasicLit, ancestors []ast.Node, aliases map[string]string) bool {
	for i := len(ancestors) - 1; i >= 0; i-- {
		switch n := ancestors[i].(type) {
		case *ast.ParenExpr:
			continue
		case *ast.UnaryExpr:
			if n.Op == token.ADD {
				continue
			}
			return false
		case *ast.BinaryExpr:
			return comparisonOp(n.Op)
		case *ast.ValueSpec, *ast.AssignStmt, *ast.KeyValueExpr, *ast.ReturnStmt,
			*ast.CallExpr, *ast.CompositeLit, *ast.SendStmt, *ast.CaseClause:
			if clockCall(n, aliases) || strconvSpec(lit, ancestors) || parserMode(lit, ancestors) || mathInfSign(lit, ancestors) {
				return false
			}
			return true
		case *ast.IndexExpr, *ast.SliceExpr:
			return lit.Value != "0"
		default:
			return false
		}
	}
	return false
}

func oneBasicArg(args []ast.Expr) bool {
	var found bool
	for _, arg := range args {
		if _, ok := arg.(*ast.BasicLit); !ok || found {
			return false
		}
		found = true
	}
	return found
}

func comparisonOp(op token.Token) bool {
	switch op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return true
	default:
		return false
	}
}

// idiom is a Go zero, error, or loop shape. It is not a firm setting.
// A named limit of 0 or 1, and a comparison such as failures >= 0, are not idioms.
func idiom(lit *ast.BasicLit, ancestors []ast.Node) bool {
	if lenBound(lit, ancestors) || loopZero(lit, ancestors) || zeroErrorReturn(lit, ancestors) || zeroConversion(lit, ancestors) || zeroMake(lit, ancestors) {
		return true
	}
	return false
}

// lenBound allows only empty-collection checks: len/cap compared with 0, or < 1 / >= 1.
// len(xs) == 2 and len(xs) == 1 stay reported. Exactly-one can be a configurable limit.
func lenBound(lit *ast.BasicLit, ancestors []ast.Node) bool {
	bin, ok := comparisonParent(ancestors)
	if !ok || !otherIsLenCap(bin, lit) {
		return false
	}
	switch lit.Value {
	case "0":
		return true
	case "1":
		return bin.Op == token.LSS || bin.Op == token.GEQ
	default:
		return false
	}
}

func comparisonParent(ancestors []ast.Node) (*ast.BinaryExpr, bool) {
	for i := len(ancestors) - 1; i >= 0; i-- {
		switch n := ancestors[i].(type) {
		case *ast.ParenExpr:
			continue
		case *ast.BinaryExpr:
			if comparisonOp(n.Op) {
				return n, true
			}
			return nil, false
		default:
			return nil, false
		}
	}
	return nil, false
}

func otherIsLenCap(bin *ast.BinaryExpr, lit *ast.BasicLit) bool {
	other := bin.X
	if exprIs(bin.X, lit) {
		other = bin.Y
	}
	call, ok := other.(*ast.CallExpr)
	if !ok {
		return false
	}
	ident, ok := call.Fun.(*ast.Ident)
	return ok && (ident.Name == "len" || ident.Name == "cap")
}

func loopZero(lit *ast.BasicLit, ancestors []ast.Node) bool {
	if lit.Value != "0" {
		return false
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		loop, ok := ancestors[i].(*ast.ForStmt)
		if !ok {
			continue
		}
		if as, ok := loop.Init.(*ast.AssignStmt); ok {
			for _, rhs := range as.Rhs {
				if exprIs(rhs, lit) {
					return true
				}
			}
		}
		cond := loop.Cond
		for {
			paren, ok := cond.(*ast.ParenExpr)
			if !ok {
				break
			}
			cond = paren.X
		}
		if bin, ok := cond.(*ast.BinaryExpr); ok && comparisonOp(bin.Op) && (exprIs(bin.X, lit) || exprIs(bin.Y, lit)) && stepsIndex(loop.Post) {
			return true
		}
	}
	return false
}

func stepsIndex(post ast.Stmt) bool {
	switch n := post.(type) {
	case *ast.IncDecStmt:
		_, ok := n.X.(*ast.Ident)
		return ok
	case *ast.AssignStmt:
		var one, extra bool
		for _, lhs := range n.Lhs {
			if _, ok := lhs.(*ast.Ident); !ok {
				return false
			}
			if one {
				extra = true
			}
			one = true
		}
		return one && !extra
	default:
		return false
	}
}

// zeroErrorReturn allows return 0, err. A bare return 0 and return 1, err stay reported.
func zeroErrorReturn(lit *ast.BasicLit, ancestors []ast.Node) bool {
	if lit.Value != "0" {
		return false
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		switch n := ancestors[i].(type) {
		case *ast.ParenExpr:
			continue
		case *ast.ReturnStmt:
			var found, others bool
			for _, result := range n.Results {
				if exprIs(result, lit) {
					found = true
					continue
				}
				others = true
			}
			return found && others
		default:
			return false
		}
	}
	return false
}

func soleArg(call *ast.CallExpr) ast.Expr {
	var one ast.Expr
	for _, arg := range call.Args {
		if one != nil {
			return nil
		}
		one = arg
	}
	return one
}

func zeroMake(lit *ast.BasicLit, ancestors []ast.Node) bool {
	if lit.Value != "0" || len(ancestors) == 0 {
		return false
	}
	call, ok := ancestors[len(ancestors)-1].(*ast.CallExpr)
	if !ok {
		return false
	}
	ident, ok := call.Fun.(*ast.Ident)
	if !ok || ident.Name != "make" {
		return false
	}
	var length ast.Expr
	seenType := false
	for _, arg := range call.Args {
		if !seenType {
			seenType = true
			continue
		}
		length = arg
		break
	}
	return length != nil && exprIs(length, lit)
}

func zeroConversion(lit *ast.BasicLit, ancestors []ast.Node) bool {
	if lit.Value != "0" || len(ancestors) == 0 {
		return false
	}
	call, ok := ancestors[len(ancestors)-1].(*ast.CallExpr)
	if !ok || !exprIs(soleArg(call), lit) {
		return false
	}
	ident, ok := call.Fun.(*ast.Ident)
	if !ok {
		return false
	}
	switch ident.Name {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "byte", "rune":
		return true
	default:
		return false
	}
}

func clockCall(n ast.Node, aliases map[string]string) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok || !isTimePackage(ident.Name, aliases) {
		return false
	}
	switch sel.Sel.Name {
	case "Date", "Unix", "UnixMilli", "UnixMicro":
		return true
	default:
		return false
	}
}

func parserMode(lit ast.Expr, ancestors []ast.Node) bool {
	for _, parent := range ancestors {
		call, ok := parent.(*ast.CallExpr)
		if !ok {
			continue
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "ParseFile" {
			continue
		}
		ident, ok := sel.X.(*ast.Ident)
		if !ok || ident.Name != "parser" {
			continue
		}
		var last ast.Expr
		for _, arg := range call.Args {
			last = arg
		}
		if last != nil && exprIs(last, lit) {
			return true
		}
	}
	return false
}

func enclosingFunc(ancestors []ast.Node) string {
	for i := len(ancestors) - 1; i >= 0; i-- {
		fn, ok := ancestors[i].(*ast.FuncDecl)
		if ok {
			return fn.Name.Name
		}
	}
	return ""
}

// fixedSite is one function whose integer literals are a fixed computational rule.
// A different function in the same file is still checked. The listed function can hide
// a later tunable; that ceiling is recorded in PONYTAIL-DEBT.md.
// ponytail: enumerated functions only. Upgrade path: delete the function from this switch.
// trigger: a configurable literal is added inside one of these functions.
func fixedSite(path, fn string) bool {
	slash := filepath.ToSlash(path)
	if strings.Contains(slash, "internal/movein/") {
		// Reading an unknown export: what makes a value a date, a ZIP code or an amount, how
		// much of a column has to agree, and where a cell stands in its row. The firm settles
		// what these leave open, column by column, so none of them is a setting.
		return true
	}
	if fn == "" {
		return false
	}
	switch {
	case strings.HasSuffix(slash, "internal/harness/accounts.go"), strings.HasSuffix(slash, "internal/harness/claude.go"), strings.HasSuffix(slash, "internal/harness/flow.go"),
		strings.HasSuffix(slash, "internal/harness/gemini.go"), strings.HasSuffix(slash, "internal/harness/harness.go"),
		strings.HasSuffix(slash, "internal/harness/import.go"), strings.HasSuffix(slash, "internal/harness/opencode.go"),
		strings.HasSuffix(slash, "internal/harness/process.go"), strings.HasSuffix(slash, "internal/harness/programs.go"):
		// The providers' own sign-in programs: private file modes, single-value channels,
		// capture groups, the ACP protocol version, comment and checksum prefixes, "no call
		// is running", and the length an error message is cut to. Times are in defaults.go.
		switch fn {
		case "useAccount", "lockRun", "claudeSignIn", "claudeRun", "brief", "SignIn", "Message", "geminiSignIn", "copyProfile", "geminiOpen", "keepGeminiToken",
			"folder", "plainJSON", "openCode", "startOpenCode", "begin", "proven", "openCodeSignIn", "openCodeModels", "start", "digester", "fetch", "extract":
			return true
		}
	case strings.HasSuffix(slash, "internal/harness/confine_linux.go"):
		// Option and value pairs, the arguments of the Landlock system calls and
		// the version of Landlock that brought truncation.
		return fn == "Exec" || fn == "confine" || fn == "ConfineSupported"
	case strings.HasSuffix(slash, "internal/core/move_in.go"), strings.HasSuffix(slash, "internal/core/move_in_hint.go"), strings.HasSuffix(slash, "internal/core/move_in_load.go"),
		strings.HasSuffix(slash, "internal/core/move_in_page.go"), strings.HasSuffix(slash, "internal/core/move_in_run.go"):
		// Private file modes, how much of a hash names a record, decimal digits, a count of
		// one, a ZIP inside a ZIP, "no money", and the last four digits that read back of an
		// ID number. Limits are in defaults.go.
		switch fn {
		case "get", "open", "moveSum", "readFiles", "think", "make", "moneyOps", "moveDiffers", "moveKey", "moveLines", "moveTime", "openLog", "peopleOps", "toInt64",
			"moveInReport", "moveMany", "stands", "tiles", "view", "launch", "moveFailure", "openPractice":
			return true
		}
	case strings.HasSuffix(slash, "internal/core/ai_setup.go"):
		// The number after a second connection's name, and the longest ID made from a name.
		return fn == "saveAIConnection" || fn == "aiFreeName" || fn == "aiID"
	case strings.HasSuffix(slash, "internal/doctender/pasu_transport.go"):
		// A key check asks for one token.
		return fn == "CheckKey"
	case strings.HasSuffix(slash, "internal/core/demo.go"):
		// The public demo reset promise is fixed at the next UTC hour.
		return fn == "demoBanner"
	case strings.HasSuffix(slash, "internal/domain/money.go"):
		// Cent scale, two fractional digits, and the int64 cent bounds.
		switch fn {
		case "ParseCents", "combineCents", "String", "Sub", "addCents", "parsePositive":
			return true
		}
	case strings.HasSuffix(slash, "internal/practice/contact_hub.go"):
		// An SSN or EIN masked to its last four digits is a fixed display rule.
		return fn == "MaskIdentifier"
	case strings.HasSuffix(slash, "internal/domain/client_access.go"):
		// Calendar day offsets for the client access window; days comes from the setting.
		return fn == "ClientAccessActive"
	case strings.HasSuffix(slash, "internal/domain/id.go"):
		// UUIDv7 byte indexes, variant bits, text groups, and the synthetic system-user id.
		switch fn {
		case "NewID", "ComposeV7", "ParseID", "Time", "formatUUID", "systemUserID":
			return true
		}
	case strings.HasSuffix(slash, "internal/db/seed.go"):
		// Synthetic row builders and the boolean-as-integer helper. Not firm limits.
		switch fn {
		case "ApplyReference", "ApplySynthetic", "insertSynthetic", "sid", "bit":
			return true
		}
	case strings.HasSuffix(slash, "internal/modules/uninstall_prepare.go"):
		// Fixed lifecycle safety limits in docs/platform/backup-format.md.
		return fn == "moduleDrainTimeout" || fn == "moduleRecoveryTimeout"
	case strings.HasSuffix(slash, "internal/modules/events.go"):
		// Decimal wire encoding and the module specs' fixed five-minute verification
		// ceiling are protocol rules, never firm tunables. Other functions stay checked.
		return fn == "VerifyWebhookHeaders" || fn == "WebhookTimestamp" || fn == "verifyWebhook" || fn == "webhookTime"
	case strings.HasSuffix(slash, "internal/core/mail.go"):
		// The RFC 2045 base64 line length of a mail attachment, "no tries yet", the step
		// from the try limit to its last wait, and the hour unit of
		// api.webhook_window_hours. Not firm limits.
		return fn == "base64Lines" || fn == "due" || fn == "retryWindow"
	case strings.HasSuffix(slash, "internal/db/ranges.go"):
		// Version allocation bands and the "exactly one band" invariant.
		switch fn {
		case "MigrationRanges", "ValidateMigrationVersions", "TaskForVersion":
			return true
		}
	case strings.HasSuffix(slash, "internal/db/migrate.go"):
		// Positive migration versions, placeholder numbers, the single held connection,
		// the first-match count passed to strings.Replace, slice positions and the two
		// words of a goose annotation.
		switch fn {
		case "LoadFS", "Apply", "ApplyCount", "Rebind", "migrateOnHeldConn", "gooseNoTransaction", "RevertConn", "HasDown", "gooseAnnotation":
			return true
		}
	case strings.HasSuffix(slash, "internal/db/goose_store.go"):
		// Ledger baseline version is the integer zero row, not a percent; moved migration
		// version numbers and the "no row yet" count are schema history, not settings.
		switch fn {
		case "ensureBaseline", "Insert", "TableExists", "check", "knownMovedMigrations", "carryMoved":
			return true
		}
	case strings.HasSuffix(slash, "internal/db/setup.go"):
		// Setup is complete when at least one admin exists. That zero is existence, not a minimum setting.
		return fn == "ReadSetup"
	case strings.HasSuffix(slash, "internal/db/settings_store.go"):
		// RowsAffected of zero means the setting key is absent, so Put inserts it.
		return fn == "Put"
	case strings.HasSuffix(slash, "internal/bootstrap/config.go"):
		// Process status 0 and 2, AES/base64/hex key widths, and the 16-character supervisor secret.
		// Those exist before the registry can be read. A different function in this file is still reported.
		return fn == "RunFrom" || fn == "runConfig" || fn == "LoadFrom" || fn == "LoadInstalledFrom"
	case strings.HasSuffix(slash, "cmd/core/main.go"):
		// Process status 0, 1, 2 and 3, the argument index of "check" and "migrate", the lowest
		// migration version, the HTTP read-header guard against slow clients and the
		// shutdown drain. None is a firm setting.
		return fn == "main" || fn == "serve" || fn == "migrate" || fn == "migrateDown" || fn == "parseVersions" || fn == "healthcheck" || fn == "setupCode" || fn == "setupLink"
	case strings.HasSuffix(slash, "cmd/core/test_install.go"):
		// Demo build only. Exit statuses and argument-count checks are command protocol.
		return fn == "testInstallCommand" || fn == "demoModuleCommand"
	case strings.HasSuffix(slash, "internal/core/sample_firm.go"):
		// Demo build only. Fixed fictional fixture sizes, prices, dates and calendar
		// durations; these are sample records, not configuration for a running firm.
		return fn == "LoadSampleFirm"
	case strings.HasSuffix(slash, "internal/core/setup_code.go"):
		// The requested 12-character credential and five-guess retirement rule are
		// fixed security rules, not firm tunables. Other functions remain checked.
		// Generation uses group offsets; comparison uses subtle's equality bit;
		// the row lock uses 0/1 for persistent completion and two required settings.
		return fn == "newSetupCode" || fn == "matchesSetupCode" || fn == "lockSetupCode" || fn == "setupWithCode"
	case strings.HasSuffix(slash, "internal/core/backups.go"):
		// Private file modes for the passphrase and uploaded archives, a page size of at
		// least one, a positive retention, the TCP port range, the length of an upload
		// token, subtle.ConstantTimeCompare's 1 for equal and the 300-character cap on a
		// restore's reason, and the minute a form upload's mark allows for the gap
		// between writing it and arming the countdown. None is a firm setting; the
		// firm's backup tunables are backups.* settings the supervisor reads, and a
		// restore's warning range is backups.restore_warning_minutes' own.
		switch fn {
		case "syncPassphrase", "page", "download", "apply", "upload", "createRestore", "makeRestore", "restoreRequest", "supervisor", "formUploadDeadline":
			return true
		}
		return false
	case strings.HasSuffix(slash, "internal/core/restoresched.go"):
		// How the restore notice reads around the countdown: called off for ten minutes,
		// finished for a day, the supervisor read once a minute (its newest restore, and
		// the running one by its id), the bound on a start that runs outside any request,
		// a backup id's 16-character time prefix, the audit entity's 32-character token
		// prefix, whole-second rounding, the warning's minutes as a duration and a
		// countdown given back with no time left starting at once, and the bound on the
		// audit row for a restore that did not start and on asking what an unsure start
		// did. The countdown itself
		// is backups.restore_warning_minutes.
		switch fn {
		case "restoreStartTimeout", "calledOffFor", "finishedFor", "noticeCacheFor", "entity", "backupMadeAt",
			"secondsLeft", "fire", "didNotStart", "newest", "track", "confirm", "arm", "resume":
			return true
		}
		return false
	case strings.HasSuffix(slash, "internal/core/restoreidem.go"):
		// Private modes for the file that keeps the restore Idempotency-Key answers and
		// its folder and lock, and one keyed request at a time. How long an answer is
		// kept is api.idempotency_retention_hours.
		return fn == "saveChecked" || fn == "writeDurable" || fn == "lockFile" || fn == "runSlot"
	case strings.HasSuffix(slash, "internal/core/backup_upload.go"):
		// Private files and the byte counts and zero offset in Content-Range.
		switch fn {
		case "upload", "receiveWhole", "writeChunk", "saveUploadFile":
			return true
		}
		return false
	case strings.HasSuffix(slash, "internal/core/backup_legacy_copy.go"):
		// The private copy folder and the decimal Content-Length.
		return fn == "keepLegacyCopy" || fn == "serveCopyRange"
	case strings.HasSuffix(slash, "internal/core/byte_range.go"):
		// Header capture groups and zero-based byte offsets.
		return fn == "parseByteRange" || fn == "within" || fn == "parseContentRange"
	case strings.HasSuffix(slash, "internal/core/mcp_transfer.go"):
		// Response recorder initialization, byte offsets, and the JSON opening brace.
		return fn == "WriteHeader" || fn == "Write" || fn == "incomplete" || fn == "rpcBinaryReply"
	case strings.HasSuffix(slash, "internal/core/updates.go"):
		// The RFC 9562 UUIDv7 layout: a 48-bit millisecond time, the version and variant
		// bits, and the 8-4-4-4-12 hex grouping.
		return fn == "eventID"
	case strings.HasSuffix(slash, "internal/core/app.go"):
		// AES-256 keys are 32 bytes, checked before any service is built.
		return fn == "Open"
	case strings.HasSuffix(slash, "internal/settings/seal.go"):
		// AES-256-GCM keys are 32 bytes. That width is not a firm setting.
		return fn == "NewSealingStore"
	case strings.HasSuffix(slash, "internal/settings/plain.go"):
		// Plain admin editors convert stored Go durations and byte counts to amount+unit
		// forms. Unit sizes (ns/µs/ms/s/min/h/day, 1<<20 MB, 1<<30 GB) are the Go/IEC
		// scales, not firm tunables; the stored values remain the registry settings.
		// A dollar is 100 cents, and 20 places covers any stored price.
		switch fn {
		case "FormatDurationPlain", "DurationParts", "ParseDurationPlain", "scaleDuration",
			"FormatBytesPlain", "BytesParts", "ParseBytesPlain", "scaleBytes",
			"parsePlainDelay", "FormatModelPricesPlain", "plural",
			"centsToDollars", "dollarsToCents", "ratText":
			return true
		}
	case strings.HasSuffix(slash, "internal/settings/case_pattern.go"):
		// Example length and digit/letter run widths are format bounds for deriving a
		// regexp from a sample case number, not firm settings.
		return fn == "DeriveCasePattern"
	case strings.HasSuffix(slash, "internal/domain/version.go"):
		// Dotted version compare walks at most four numeric parts; those widths are the
		// version form, not firm settings.
		return fn == "NewerVersion" || fn == "versionParts" || fn == "prerelease" || fn == "comparePrerelease"
	case strings.HasSuffix(slash, "internal/dashboard/settings_view.go"):
		// templateDict walks key/value pairs for nested HTML templates. The step of two
		// is a map literal shape, not a firm limit.
		return fn == "templateDict"
	case strings.HasSuffix(slash, "internal/identity/params.go"):
		// Argon2id, RFC 6238 TOTP, the API password minimum, the AES-256 width,
		// the one-proof rule, and the minute named by security.api_rate_per_minute.
		switch fn {
		case "argonTime", "argonMemory", "argonThreads", "argonKeyLen", "saltLen",
			"totpBytes", "totpPeriod", "totpDigits", "totpSkew", "hotpDigits",
			"recoveryCount", "recoveryCodeBytes", "tokenBytes", "minPassword", "aesKey",
			"perMinuteWindow", "singleFactor", "lockWaitNanos", "lockPauseNanos":
			return true
		}
	case strings.HasSuffix(slash, "internal/identity/totp.go"):
		// RFC 4226 dynamic truncation and the step counter.
		switch fn {
		case "hotp", "acceptedStep":
			return true
		}
	case strings.HasSuffix(slash, "internal/identity/password.go"):
		// PHC field positions and the constant-time success value.
		switch fn {
		case "parsePHC", "constantTimeEqual":
			return true
		}
	case strings.HasSuffix(slash, "internal/identity/token.go"):
		// Challenge token parts and recovery-code groups.
		switch fn {
		case "openChallenge", "grouped":
			return true
		}
	case strings.HasSuffix(slash, "internal/identity/pgstore.go"):
		// Boolean columns are stored as 0 and 1.
		return fn == "flag"
	case strings.HasSuffix(slash, "internal/practice/catalog.go"):
		// Field-diff indexes into a fixed old/new pair. Not a firm limit.
		return fn == "changedFields"
	case strings.HasSuffix(slash, "internal/practice/conflicts.go"):
		// Name-score bands, trigrams, soundex, and insertion-sort indexes.
		// The firm floor is practice.conflict_score_minimum, read from the registry.
		switch fn {
		case "RunConflictCheck", "ScoreName", "containsName", "dice", "grams", "itoa", "normName", "sortHits", "strconvHits", "soundex":
			return true
		}
	case strings.HasSuffix(slash, "internal/practice/contacts.go"):
		// Phone order, change-pair split, the 32-byte AES key, and contact sort indexes.
		switch fn {
		case "ChangePhone", "contactChanges", "sealSSN", "sortContacts":
			return true
		}
	case strings.HasSuffix(slash, "internal/practice/custom.go"):
		// Money base 10, CSV column skip, field sort, and slug separators.
		switch fn {
		case "canonicalValue", "mattersCSV", "shownFields", "slug":
			return true
		}
	case strings.HasSuffix(slash, "internal/practice/history.go"):
		// Page cursor index. Window and page size come from the activity registry keys.
		return fn == "Activity"
	case strings.HasSuffix(slash, "internal/practice/http.go"):
		// One custom value, and a CSRF token of 32 bytes.
		return fn == "csrf" || fn == "oneCustomValue"
	case strings.HasSuffix(slash, "internal/practice/memindex.go"):
		// A comparator's result: a primary party sorts before the others.
		return fn == "compare"
	case strings.HasSuffix(slash, "internal/practice/matters.go"):
		// Close-warning sentinels, glance zeros, YYYY-NNNN width, matter sort indexes, and
		// a matter page's offset and size checks.
		// The billing increment is billing.time_increment_minutes.
		switch fn {
		case "closeWarnings", "glance", "nextNumber", "openRank", "sortMatters", "ListMattersPage":
			return true
		}
	case strings.HasSuffix(slash, "internal/billing/unbilled.go"):
		// Unbilled report reader (AC-017): its column count, keyset batch and decode chunk
		// sizes, wire column indexes, and the 8-byte binary BIGINT. Buffer and round-trip
		// sizes, not firm limits.
		switch fn {
		case "unbilledSizes", "streamUnbilled", "wireInt":
			return true
		}
	case strings.HasSuffix(slash, "internal/billing/projection.go"):
		// billing_aging column indexes in its readers.
		return fn == "Aging" || fn == "loadAging" || fn == "agingFields"
	case strings.HasSuffix(slash, "internal/billing/reportjson.go"):
		// Report JSON writer (AC-017): decimal base, write-buffer sizes, separators, and
		// the eight-byte word masks of its plain-ASCII test.
		switch fn {
		case "WriteJSON", "appendJSONValue", "appendJSONString", "plain8":
			return true
		}
	case strings.HasSuffix(slash, "internal/billing/reports.go"):
		// The unbilled row writer's decimal base.
		return fn == "appendJSON"
	case strings.HasSuffix(slash, "internal/billing/invoices.go"):
		// Hours text: decimal base and two fraction digits, as "%d.%02d" writes them.
		return fn == "appendHours"
	case strings.HasSuffix(slash, "internal/billing/pdf_rows.go"):
		// Invoice PDF text: regexp capture-group indexes, a single unit for expenses and flat
		// fees, two cent digits, thousands grouping, and the first letter of a status.
		switch fn {
		case "pdfRow", "parseCents", "dollars", "statusLabel":
			return true
		}
	case strings.HasSuffix(slash, "internal/billing/pdf.go"):
		// Logo decoding: zero-size image checks and the opaque alpha value of 8-bit color.
		// Text drawing: the one-run check that keeps an all-Latin-1 string a single Tj.
		return fn == "parseLogo" || fn == "flateImage" || fn == "text"
	case strings.HasSuffix(slash, "internal/pdffont/pdffont.go"):
		// PDF font objects: run indexes, code numbering from 1, descriptor flags and stem
		// widths, object offsets, subset-tag letters, and the 100-entry bfchar blocks the
		// CMap format allows. Fixed by the PDF format, not firm limits.
		switch fn {
		case "Split", "Use", "Objects", "tag", "toUnicode":
			return true
		}
	case strings.HasSuffix(slash, "internal/pdffont/ttf.go"):
		// TrueType tables: byte offsets, field widths, table tags, cmap formats, glyph
		// flags and checksum constants of the sfnt format. Not firm limits.
		switch fn {
		case "parse", "readCmap", "cmap4", "cmap12", "readLoca", "readAdvances", "scale", "Width",
			"components", "Subset", "writeSfnt", "checksum", "u16", "u32":
			return true
		}
	case strings.HasSuffix(slash, "internal/billing/money.go"):
		// Exact multiplication: a zero factor and the int64 overflow check.
		return fn == "product"
	case strings.HasSuffix(slash, "internal/practice/notes.go"):
		// Empty-page sentinel and note sort indexes. Page size is notes.page_size.
		return fn == "ListNotes" || fn == "sortNotes"
	case strings.HasSuffix(slash, "internal/practice/reports.go"):
		// Aging buckets and cent formatting. Not firm limits.
		return fn == "ARAging" || fn == "TrustBalancesReport"
	case strings.HasSuffix(slash, "internal/practice/screens.go"):
		// The cf_ prefix is three characters. The rest of the key is the field id.
		return fn == "contactCustomPost"
	case strings.HasSuffix(slash, "internal/practice/seal.go"):
		// AES-256-GCM keys are 32 bytes.
		return fn == "openIdentifier"
	case strings.HasSuffix(slash, "internal/practice/search.go"):
		// Scope counter, weekday calendar, result sort indexes, and searched-field
		// indexes. Character and hit limits are the search registry keys.
		switch fn {
		case "Search", "groupActivity", "searchInvoices", "sortMatterRows", "searchMatters", "searchPeople":
			return true
		}
	case strings.HasSuffix(slash, "internal/modules/inbound.go"):
		// Per-hook rate window and Retry-After floor; byte/rate ceilings are settings.
		switch fn {
		case "allow", "inboundWebhook":
			return true
		}
	case strings.HasSuffix(slash, "internal/modules/public.go"):
		// Public page rate window and Retry-After floor; rate/bytes are settings (CORE-32).
		switch fn {
		case "allow", "evict", "publicPage", "clientIP", "remoteHost", "proxyPeer", "submittedPublicCSRF", "publicCookieSecure",
			"isOpaqueOrigin", "applyOpaqueOriginCORS", "answerOpaqueOriginCORS", "LooksLikePublicStep", "AuthenticatePublicStep",
			"RequirePublicOperation", "PublicStepKey":
			return true
		}
	case strings.HasSuffix(slash, "internal/modules/steptoken.go"):
		// Step-token default TTL and CSRF width (CORE-32); not firm settings.
		switch fn {
		case "IssueStepToken", "VerifyStepToken", "IssuePublicCSRF", "IssueSignedPublicCSRF", "CheckPublicCSRF", "CheckSignedPublicCSRF", "CheckPublicStep",
			"AuthenticatePublicStep", "RequirePublicOperation", "LooksLikePublicStep", "PublicStepKey":
			return true
		}
	case strings.HasSuffix(slash, "internal/modules/contracts.go"):
		// Contract proxy body floor uses modules.contract_call_max_bytes (CORE-31).
		switch fn {
		case "CallContract", "PushContractEvent", "LinkContract", "UnlinkContract", "linkedProvider", "ListLinkedProviders", "ListContractLinks", "auditContractCall":
			return true
		}
	case strings.HasSuffix(slash, "internal/modules/contracts_http.go"):
		return fn == "callContract" || fn == "pushContractEvent"
	case strings.HasSuffix(slash, "internal/modules/banner.go"):
		// Banner height floor uses domain.StaffBannerDefaultHeight (CORE-34).
		return fn == "ListStaffBanners" || fn == "BannerHTML" || fn == "PutBannerOrder"
	case strings.HasSuffix(slash, "internal/modules/manifest.go"):
		// Manifest path/height grammar for staff_banner (CORE-34).
		return fn == "validateStaffBanner" || fn == "validateProvides" || fn == "validateConsumes" ||
			fn == "validatePublicPages" || fn == "checkManifest"
	case strings.HasSuffix(slash, "internal/modules/nav.go"):
		// Badge cache TTL and fetch timeout; order default is domain.SidebarDefaultOrder.
		switch fn {
		case "NavEntries", "badgeCounter", "fetchBadge":
			return true
		}
	case strings.HasSuffix(slash, "internal/modules/secrets.go"):
		// RowsAffected zero means missing; max counts are domain.ModuleSecret*.
		switch fn {
		case "PutSecret", "PutSecretIfAbsent", "putSecret", "GetSecret", "DeleteSecret":
			return true
		}
	case strings.HasSuffix(slash, "internal/trust/service.go"):
		// A date's bounds are calendar days in the firm's zone, and UTC-12 is the
		// westernmost zone there is. Not firm limits.
		return fn == "dayEnd" || fn == "dayStart" || fn == "latestDayEnd" || fn == "localMidnight"
	case strings.HasSuffix(slash, "internal/trust/bankupload.go"):
		// AES-256 needs a 32-byte key, and a non-positive idle time is refused. Fixed
		// rules of the cipher and of the setting's meaning, not firm limits.
		return fn == "newUploadKey" || fn == "uploadLife"
	case strings.HasSuffix(slash, "internal/trust/ledger.go"):
		// A check claimed by another run deletes no row, and the newest entry is one
		// entry. Not firm limits.
		return fn == "flagRebuilt"
	case strings.HasSuffix(slash, "internal/core/carryovers.go"):
		// The request key cap is the API contract's maxItems, the audit value names up to
		// a fixed number of keys before it counts the rest, and counts never go below
		// zero. Not firm limits.
		switch fn {
		case "carryKeys", "carryAudit", "shownCarry", "carryJobShown":
			return true
		}
	case strings.HasSuffix(slash, "internal/core/backups_admin.go"):
		// One list or many: English singular and plural. Not a firm limit.
		return fn == "carryUnopenedLine"
	case strings.HasSuffix(slash, "internal/dashboard/backups_tab.go"):
		// Singular and plural of record labels, and the letters a plural looks at. Not
		// firm limits.
		switch fn {
		case "carrySummary", "CarryCount", "carryPlural":
			return true
		}
	case strings.HasSuffix(slash, "internal/trust/create_notification.go"):
		// Exactly-one recipient rule; title max is domain.NotificationTitleMaxChars.
		return fn == "CreateNotification"
	case strings.HasSuffix(slash, "internal/trust/module_mail.go"):
		// Recipient and body ceilings are domain.ModuleMail*; exactly-one recipient rule.
		return fn == "SendModuleMail"
	case strings.HasSuffix(slash, "internal/core/directory.go"):
		// Positive limit and non-negative cursor offset checks; ids max is domain.DirectoryIDsMax.
		switch fn {
		case "directoryIDs", "directoryPageArgs", "directoryRoleFilter":
			return true
		}
	case strings.HasSuffix(slash, "internal/practice/mail_match.go"):
		// Match list caps and via ranks are contract bounds (CORE-26).
		switch fn {
		case "mailViaRankOf", "trimMailList", "trimMailIDs", "MatchMail", "caseNumberInName", "isMailTokenChar":
			return true
		}
	case strings.HasSuffix(slash, "internal/billing/processor.go"):
		// Pending-grant day floor and hour scale; lifetime comes from settings.
		switch fn {
		case "processorGrant", "InitiateProcessorPayment", "CreateProcessorPayment", "UpdateProcessorPaymentStatus":
			return true
		}
	case strings.HasSuffix(slash, "internal/billing/refunds.go"):
		// Zero/positive amount checks and refund state ranks.
		switch fn {
		case "CreatePaymentRefund", "UpdatePaymentRefundStatus", "completeRefund", "refundedPending", "positive":
			return true
		}
	case strings.HasSuffix(slash, "internal/billing/core_rows.go"):
		// Boolean expense column stored as 0/1, and the one-time backfill marker count (CORE-36).
		return fn == "expenseBillableFlag" || fn == "RebuildCoreRows"
	case strings.HasSuffix(slash, "internal/core/http.go"):
		// Per-operation service-principal window named by modules.service_call_limit.* (CORE-30).
		switch fn {
		case "serviceCallWindow", "serviceCallLimitOK", "enforceServiceCallLimit":
			return true
		}
	case strings.HasSuffix(slash, "internal/core/mail_auth.go"):
		// Match/filing token TTL and secret width (CORE-26/27).
		switch fn {
		case "mailAuthTTL", "sealMailAuth", "openMailAuth", "issueMatchToken", "openMatchToken",
			"issueFilingGrant", "openFilingGrant", "sealTaskAuth", "openTaskAuth":
			return true
		}
	case strings.HasSuffix(slash, "internal/core/client_access.go"):
		return fn == "clientOnlyUser" || fn == "tempPassword" || fn == "createClientAccess" ||
			fn == "clientAccessRoutes" || fn == "passwordChangeGate" || fn == "issueTemporaryPassword"
	case strings.HasSuffix(slash, "internal/identity/client_access.go"):
		return fn == "TemporaryPassword" || fn == "TempPassword" || fn == "RandomTempPassword" || fn == "GenerateTempPassword"
	case strings.HasSuffix(slash, "internal/modules/devices.go"):
		// Unused-day lapse and context-token TTL (CORE-28).
		switch fn {
		case "deviceContextTTL", "deviceUnusedCutoff", "CreateModuleDeviceGrant", "ListModuleDeviceGrants",
			"RevokeModuleDeviceGrant", "RevokeDevicesForUser", "ExchangeModuleDeviceGrant", "deviceConnectPage", "lapseUnused":
			return true
		}
	case strings.HasSuffix(slash, "internal/files/versions.go"):
		// Archive zip path grammar (CORE-21): length, control bytes, segments.
		switch fn {
		case "archiveZipPath", "resolveArchive", "Archive", "createArchive", "validateArchiveEntry":
			return true
		}
	case strings.HasSuffix(slash, "internal/files/files.go"):
		// Rune offsets inside a search excerpt; its length is search.excerpt_chars.
		return fn == "excerpt" || fn == "excerptOf"
	case strings.HasSuffix(slash, "internal/calendar/ical.go"):
		// RFC 5545 folds content lines at 75 octets. A protocol width, not a firm setting.
		return fn == "foldWidth"
	case strings.Contains(slash, "internal/courtcal/"):
		// Date grammar, excerpt widths, SQL 0/1 flags, and the one-hour hold when an
		// order states no end. The worker's lease, retry, and attempt limits are
		// courtcal.* settings, so those functions stay checked.
		switch fn {
		case "RunOnce", "Run", "publicationStopped", "jobTiming":
			return false
		default:
			return true
		}
	case strings.HasSuffix(slash, "internal/core/court_calendar.go"):
		// Notification flags are stored as 0/1, the rules skip a zero offset, and the
		// text read stops at the same byte cap file processing uses.
		switch fn {
		case "enqueueCourtNotice", "courtWants", "courtRules", "courtIntSetting":
			return true
		}
	case strings.Contains(slash, "/pkg/modulekit/forms/"):
		// CORE-33 forms kit: comparison ranks, AES key width, parse indexes; answers stay in the module.
		switch fn {
		case "DecodeAutosave", "AutosaveHandler", "AutosaveHandlerForm", "ParseFormAnswers", "parsePostedAnswers",
			"parseFieldInto", "parseRepeating", "parseNumberAnswer", "parseDateAnswer", "parseAddress", "parseBool",
			"decodeAutosaveRequest", "patchFromForm", "formFields", "formAutosaveAttrs",
			"splitRepeatingKey", "jsonStringEscape", "renderRepeatRow", "inValue", "compareValue",
			"compareCount", "cmp", "cmpCount", "Eval", "validateField", "Validate", "ValidateScreen",
			"KeyBytes", "EnsureKey", "LoadKey", "EncryptMasked", "DecryptMasked", "SealAnswers",
			"MergeFormSubmit", "maskedFieldIDs", "applyFormsOpaqueCORS", "ClearMaskedValue",
			"CreateSecretIfAbsent", "PutSecret", "GetSecret", "PutSecretIfAbsent", "secretURL", "secretAPIError",
			"isConflict", "authorize", "put", "client", "disabledIfUnknown", "lastValue", "keyPosted",
			"unknownPosted", "addressPosted", "repeatingPosted", "applyUnknownClear":
			return true
		}
	case strings.Contains(slash, "internal/trust/bankstatement/"):
		// PRD 7.4 statement file formats: OFX date and zone widths, cent scale and the
		// int64 digit bound, Windows-1252 and UTF-16 code points, CSV column positions
		// and the mapping preview's row count. File grammar, not firm settings.
		switch fn {
		case "DetectFormat", "Error", "FormatCents", "LineID", "ParseCSV", "ParseDate", "ParseOFX",
			"ProposeMapping", "capitalize", "countLines", "cp1252Rune", "csvAmount", "decimalComma",
			"decodeCP1252", "decodeEntities", "decodeOFX", "decodeUTF16", "direction", "entity", "find",
			"grouped", "guessColumns", "indexFold", "maskCell", "newAccount", "parseAmount", "parseDecimal",
			"parseOFXAmount", "parseOFXDate", "parseOFXOffset", "parseTree", "quoteList", "readCSV",
			"sniffDelimiter", "unBOM", "unsignedWithDirection":
			return true
		}
	case strings.Contains(slash, "/internal/calsync/msgraph/"):
		// Microsoft's own protocol values: AADSTS codes, expires_in and Retry-After
		// seconds, Graph's 10,080 minute subscription limit and 128 character
		// clientState, date widths, and the window's day offsets from
		// calendar.sync_window_days. None is a firm setting.
		// In the sync adapter: an all-day event ends the next day, a subscription is
		// renewed an hour before Graph's limit, and a notice post's first entry sets the
		// client state the rest must match.
		switch fn {
		case "New", "accessToken", "personalAddress", "regionalSuffix", "retryAfter", "Delta", "WindowAround",
			"Is", "tokenFailure", "parseGraphDate", "EventSubscriptionLimit", "CreateSubscription",
			"NewClientState", "ReadNotifications", "TestConnection", "input", "subscriptionLife", "ReadPush":
			return true
		}
	case strings.HasSuffix(slash, "internal/calsync/google/provider.go"):
		// An all-day event with no end date, or one not after its start, ends the next
		// day. A calendar rule, not a firm setting.
		return fn == "remote" || fn == "event"
	case strings.HasSuffix(slash, "internal/calsync/engine.go"):
		// An all-day event's bounds are calendar days in the firm's zone; one with no
		// length ends the next day.
		return fn == "times"
	case strings.HasSuffix(slash, "internal/practice/service.go"):
		// AES-256-GCM key width and the position of @ in an email address.
		switch fn {
		case "NewWithKey", "identifierKey", "validEmail":
			return true
		}
	default:
		return false
	}
	return false
}

// validationBound allows comparisons inside validateSpecial. They bound a value's format
// (a confidence fraction, a day list up to 365). A const or a call in that function is still reported.
func validationBound(path string, lit *ast.BasicLit, ancestors []ast.Node) bool {
	if !strings.HasSuffix(filepath.ToSlash(path), "internal/settings/registry.go") {
		return false
	}
	if enclosingFunc(ancestors) != "validateSpecial" {
		return false
	}
	_, ok := comparisonParent(ancestors)
	return ok
}

func mathInfSign(lit ast.Expr, ancestors []ast.Node) bool {
	basic, ok := lit.(*ast.BasicLit)
	if !ok || basic.Value != "0" {
		return false
	}
	for _, parent := range ancestors {
		call, ok := parent.(*ast.CallExpr)
		if !ok {
			continue
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "IsInf" {
			continue
		}
		ident, ok := sel.X.(*ast.Ident)
		if !ok || ident.Name != "math" {
			continue
		}
		var second ast.Expr
		seen := false
		extra := false
		for _, arg := range call.Args {
			if !seen {
				seen = true
				continue
			}
			if second != nil {
				extra = true
				break
			}
			second = arg
		}
		if !extra && second != nil && exprIs(second, lit) {
			return true
		}
	}
	return false
}

// strconvSpec reports a base or bit-size argument of strconv.ParseInt, ParseUint, or ParseFloat.
func strconvSpec(lit ast.Expr, ancestors []ast.Node) bool {
	for _, parent := range ancestors {
		call, ok := parent.(*ast.CallExpr)
		if !ok {
			continue
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		name, ok := sel.X.(*ast.Ident)
		if !ok || name.Name != "strconv" {
			continue
		}
		switch sel.Sel.Name {
		case "ParseInt", "ParseUint", "ParseFloat":
		default:
			continue
		}
		seen := false
		for _, arg := range call.Args {
			if !seen {
				seen = true
				continue
			}
			if exprIs(arg, lit) {
				return true
			}
		}
	}
	return false
}

func exprIs(expr, lit ast.Expr) bool {
	for {
		if expr == lit {
			return true
		}
		paren, ok := expr.(*ast.ParenExpr)
		if !ok {
			return false
		}
		expr = paren.X
	}
}

func importAliases(file *ast.File) map[string]string {
	aliases := map[string]string{}
	for _, imp := range file.Imports {
		pkg, err := strconv.Unquote(imp.Path.Value)
		if err != nil || imp.Name != nil && (imp.Name.Name == "." || imp.Name.Name == "_") {
			continue
		}
		local := pkg
		if strings.Contains(pkg, "/") {
			local = pkg[strings.LastIndex(pkg, "/")+1:]
		}
		if imp.Name != nil {
			local = imp.Name.Name
		}
		aliases[local] = pkg
	}
	return aliases
}

func isEnvPackage(name string, aliases map[string]string) bool {
	return packagePath(name, aliases) == "os" || packagePath(name, aliases) == "syscall" || (aliases[name] == "" && (name == "os" || name == "syscall"))
}

func isTimePackage(name string, aliases map[string]string) bool {
	return packagePath(name, aliases) == "time" || (aliases[name] == "" && name == "time")
}

func packagePath(name string, aliases map[string]string) string {
	if pkg, ok := aliases[name]; ok {
		return pkg
	}
	return ""
}

func envAllowed(path string) bool {
	return strings.HasSuffix(filepath.ToSlash(filepath.Dir(path)), "internal/bootstrap")
}

// defaultFile is only the registry and domain default declarations, plus tests.
// Other files are scanned. Fixed computational rules are function-scoped in fixedSite,
// not whole-file allowlists. ranges.go is not exempt: only MigrationRanges and its
// invariant helpers are.
func defaultFile(path string) bool {
	slash := filepath.ToSlash(path)
	if strings.HasSuffix(slash, "_test.go") {
		return true
	}
	switch {
	case strings.HasSuffix(slash, "internal/settings/definitions.go"):
		return true
	case strings.HasSuffix(slash, "internal/domain/defaults.go"):
		return true
	default:
		return false
	}
}

func anchored(value string) bool {
	switch value {
	case domain.LawCraftCommit, domain.AvailableDatesTitle, domain.LabelingModel, domain.NamingPattern, domain.MatterNumberFormat:
		return true
	default:
		return false
	}
}
