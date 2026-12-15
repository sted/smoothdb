package database

import (
	"context"
	"math"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5/pgconn"
)

type Filters = url.Values
type Request = http.Request

// Field represents a column and its attributes in the different parts of a query: select, where, order, etc clauses
type Field struct {
	name      string   // field name
	tablename string   // table name
	relPath   []string // sequence of relations, tables or labels, including the field's own table
	jsonPath  string   // json expression like "->a->b->>c"
	last      string   // the last item of the field: field name or json item
}

// SelectField can contain a selected field or a relationship with another table.
// For example, select=id,name,other(name) will produce:
//  1. a SelectField with field.name = "id"
//  2. a SelectField with field.name = "name"
//  3. a SelectField with an empty field and a SelectRelation with relation.name = "other",
//     itself with a SelectField in relation.fields with field.name = "name".
//
// label is used as an alias both for a field and a relation.
type SelectField struct {
	field     Field           // field info
	label     string          // label for the field or the nested relation
	cast      string          // type cast for the field (before aggregation)
	aggregate string          // aggregate function: avg, count, max, min, sum
	aggCast   string          // type cast for the aggregate result (after aggregation)
	relation  *SelectRelation // relation (can be null)
}

// SelectRelation stores information about a relationship, expressed in the select clause like:
// /table?select=id,name,other1(name),...other2(id)
type SelectRelation struct {
	name   string        // the (related) table name
	parent string        // the parent table
	spread bool          // has a spread operator?
	inner  bool          // is an inner join?
	fk     string        //
	fields []SelectField // requested fields
}

type OrderField struct {
	field       Field
	relation    string // for related orders: the relation/label name (empty for regular orders)
	descending  bool
	invertNulls bool
}

type WhereConditionNode struct {
	id         int // its index in the build state of the filters (see buildState), from 1
	field      Field
	operator   string
	opSource   string
	opArgs     []string
	opModifier string // "any" or "all" modifier for operators like eq(any), like(all), etc.
	not        bool
	values     []string
	nullAt     []int // indexes of the values that are SQL NULL: an unquoted null in an any/all list
	children   []*WhereConditionNode
}

func (node *WhereConditionNode) isRootNode() bool {
	return node.operator == "" && node.field.name == ""
}

// isContainer reports whether node is the root or a boolean operator (and,
// or): a node that holds conditions instead of being one. It is decided by
// the operator, never by an empty field name.
func (node *WhereConditionNode) isContainer() bool {
	return node.operator == "" || node.operator == "AND" || node.operator == "OR"
}

// RecursiveInfo holds the parameters for a recursive CTE query.
// StartField/StartValue define the base case; RecurseField defines the FK to follow.
type RecursiveInfo struct {
	StartField       string              // column for base case (e.g. "id")
	StartValue       string              // seed value (e.g. "5")
	RecurseField     string              // FK column to follow (e.g. "manager_id")
	MaxDepth         int                 // max depth; -1 = unlimited (capped by server max)
	ExcludeStart     bool                // true when "after" operator is used instead of "start"
	RecurseUp        bool                // true for recurse!up — follow the FK toward ancestors (single-table only)
	ViaTable         string              // edge table for multi-table recursion (empty = single-table)
	ViaFromCol       string              // edge table column matching the start value (e.g. "src_id")
	ViaToCol         string              // edge table column linking to main table's start field (e.g. "dst_id")
	ViaConditions    *WhereConditionNode // parsed filter tree for the edge table
	ViaBidirectional bool                // true for via!both(...) — follow edges in either direction
	WalkConditions   *WhereConditionNode // filters that prune the walk (walk.* prefix); plain filters are result filters
}

// QueryParts is the root of the AST produced by the request parser
type QueryParts struct {
	selectFields        []SelectField
	columnFields        map[string]struct{}
	conflictFields      map[string]struct{}
	orderFields         []OrderField
	limit               string
	offset              string
	whereConditionsTree *WhereConditionNode
	recursive           *RecursiveInfo
	nodeCount           int // how many filter nodes the trees have (see WhereConditionNode.id)
	// the primary key values of a PUT, from its filters (see putConditions)
	putConditions []putCondition
	// a LIMIT or an OFFSET beyond 64 bits, see pageOverflow
	limitHuge, offsetHuge string
}

type QueryOptions struct {
	Schema string
	// SchemaNegotiated says that the response names Schema in a
	// Content-Profile header: the request names the schema, or more than
	// one schema is exposed (PostgREST ApiRequest.hs, getSchema)
	SchemaNegotiated     bool
	ContentType          string // json, csv
	ReturnRepresentation bool
	// Return is the return preference: "representation", "minimal",
	// "headers-only", or "" when the request sends none
	Return               string
	MergeDuplicates      bool
	IgnoreDuplicates     bool
	ParamsAsSingleObject bool
	TxCommit             bool
	TxRollback           bool
	Singular             bool
	HasRange             bool
	RangeMin             int64
	RangeMax             int64
	Count                string // exact, estimated: the request counts its rows
	// CountPreference is the first count preference of the request: exact,
	// planned or estimated, honoured or not
	CountPreference string
	JQ              string // jq program from the jq= query parameter
	JQArgs          string // raw JSON object from the jq_args= query parameter
	// Plan is the plan the request asks for, nil for its rows (see
	// PlanRequest)
	Plan *PlanRequest
	// Inserted is the number of rows a merge-duplicates insert created, as
	// opposed to the rows it updated; -1 when the executor of an insert does
	// not count them (written by the executor, see insertedCounter)
	Inserted int64
	// Total is the total of a counted read (Count set), written by the
	// executor: the rows that the request selects, whatever its range
	Total int64
	// set by buildAfterSelect for a ranged count: the statement that answers
	// the total, sent in the same batch after the page (see runRead), and,
	// when the page stores the total, the statement that clears it first
	totalQuery   string
	totalValues  []any
	totalPrelude string
	// accept holds the Accept headers as given, for the PGRST107 error
	accept []string
	// ResolutionApplied says that the insert applied the resolution
	// preference: it has a conflict target (written by the executor)
	ResolutionApplied bool
	// set by the executor of a merge-duplicates insert: the statement that
	// answers Inserted, sent in the same batch after the insert
	insertedQuery string
	// set by the executor of an insert with return=headers-only: the rows
	// go to a LocationSerializer
	locate bool
	// ReadMarker says that the request asks for a read marker (Prefer:
	// read-marker, see readmarker.go)
	ReadMarker bool
	// Marker is the read marker of a read of a table or a view that asks for
	// one, written by the executor; "" when the read has none
	Marker string
	// set by Select: the statement of the provider, sent in the same batch
	// before every other statement of the read
	markerQuery string
}

// RequestParser is the interface used to parse the query string in the request and
// extract the significant headers.
// Initially we will support PostgREST mode and later perhaps others (Django?).
type RequestParser interface {
	parse(mainTable string, filters Filters) (*QueryParts, error)
	getQueryOptions(req *Request) QueryOptions
	filterParameters(filters Filters) Filters
}

type PostgRestParser struct {
	src     string // the string scanned last (see scan)
	sep     string // its separators, to rescan a part of it (see rawValue)
	longSep []string
	tokens  []string
	quoted  []bool // for each token, whether it was quoted in the source
	ends    []int  // for each token, the offset in src just past it
	scanned int    // the offset in src where scanning resumes (see fill)
	cur     int
	nodes   int  // the filter nodes created so far (see WhereConditionNode.id)
	pastEnd bool // the last read was at the end of input and did not move (see back)
	depth   int  // current boolean-filter recursion depth (see maxFilterDepth)
}

// maxFilterDepth caps the nesting of boolean filters (and/or) so a crafted query
// string cannot overflow the goroutine stack through cond -> booleanOp -> cond.
// Real queries never approach this.
const maxFilterDepth = 100

// pageInt is a limit or an offset as Haskell's readMaybe reads an Integer.
// A value within 64 bits is v; a value beyond is only its sign (inf) and
// its digits, because the sign and the size decide the answer and parsing
// a long number costs time.
type pageInt struct {
	set    bool   // the value is an integer
	inf    int    // 0 within 64 bits, +1 or -1 beyond
	v      int64  // the value within 64 bits
	digits string // without sign and leading zeros: the text of v when v >= 0, the magnitude beyond 64 bits
}

// readPageInt reads s as readMaybe reads an Integer: spaces around, an
// optional minus sign and digits. It allocates nothing.
func readPageInt(s string) pageInt {
	s = strings.TrimSpace(s)
	digits, neg := strings.CutPrefix(s, "-")
	if digits == "" {
		return pageInt{}
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return pageInt{}
		}
	}
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return pageInt{set: true, digits: "0"}
	}
	if len(digits) <= 19 { // below 10^19: it fits a uint64
		var u uint64
		for i := 0; i < len(digits); i++ {
			u = u*10 + uint64(digits[i]-'0')
		}
		switch {
		case !neg && u <= math.MaxInt64:
			return pageInt{set: true, v: int64(u), digits: digits}
		case neg && u <= 1<<63:
			return pageInt{set: true, v: int64(-u)}
		}
	}
	sign := 1
	if neg {
		sign = -1
	}
	return pageInt{set: true, inf: sign, digits: digits}
}

// sign returns -1, 0 or +1.
func (n pageInt) sign() int {
	switch {
	case n.inf != 0:
		return n.inf
	case n.v < 0:
		return -1
	case n.v > 0:
		return 1
	}
	return 0
}

// pageRange removes limit and offset from filters and returns them as
// pageRangeOf does.
func pageRange(filters Filters) (limit, offset, limitHuge, offsetHuge string, err error) {
	limits, offsets := filters["limit"], filters["offset"]
	delete(filters, "limit")
	delete(filters, "offset")
	return pageRangeOf(limits, offsets)
}

// pageRangeOf returns the LIMIT and the OFFSET of the request, "" for none,
// as PostgREST's getRanges computes them (QueryParams.hs, ApiRequest.hs,
// RangeQuery.hs). The last occurrence of each parameter counts. The two
// make one range, from the offset for limit rows, intersected with the
// rows from 0. A value that is not an integer, or an empty one, counts as
// absent: with an offset, a limit of no integer has length 0. An empty range
// is 416 PGRST103, except the range that ends at row -1, which is limit 0.
// A LIMIT or an OFFSET beyond 64 bits comes back in limitHuge or
// offsetHuge: the Range header or maxRows can still replace it, see
// pageOverflow. It allocates nothing when the values are within 64 bits
// and the LIMIT and the OFFSET are the values given.
func pageRangeOf(limits, offsets []string) (limit, offset, limitHuge, offsetHuge string, err error) {
	hasLimit, hasOffset := len(limits) > 0, len(offsets) > 0
	var l, o pageInt
	if hasLimit {
		l = readPageInt(limits[len(limits)-1])
	}
	if hasOffset {
		o = readPageInt(offsets[len(offsets)-1])
	}
	switch {
	case !hasOffset:
		// [0, l-1]
		if !l.set {
			return
		}
		switch l.sign() {
		case 0:
			return "0", "", "", "", nil
		case -1:
			return "", "", "", "", negativeLimit
		}
		if l.inf != 0 {
			return "", "", l.digits, "", nil
		}
		return l.digits, "", "", "", nil
	case !hasLimit:
		// [o, infinity): a negative offset is cut to 0
		if !o.set || o.sign() <= 0 {
			return
		}
		if o.inf != 0 {
			return "", "", "", o.digits, nil
		}
		return "", o.digits, "", "", nil
	}
	// [o, o+l-1], with 0 for a value that is not an integer
	if o.sign() >= 0 {
		switch {
		case l.sign() == 0 && o.sign() == 0:
			return "0", "", "", "", nil
		case l.sign() <= 0:
			return "", "", "", "", negativeLimit
		}
		if l.inf != 0 {
			limitHuge = l.digits
		} else {
			limit = l.digits
		}
		if o.inf != 0 {
			offsetHuge = o.digits
		} else if o.v > 0 {
			offset = o.digits
		}
		return
	}
	// a negative offset: the range is [0, o+l-1], so the limit is o+l
	if l.sign() <= 0 {
		return "", "", "", "", negativeLimit
	}
	sum := 0 // the sign of o+l
	switch {
	case o.inf == 0 && l.inf == 0:
		// o < 0 < l: the sum cannot overflow
		if s := o.v + l.v; s > 0 {
			return strconv.FormatInt(s, 10), "", "", "", nil
		} else if s < 0 {
			sum = -1
		}
	case o.inf == 0:
		sum = 1 // l beyond 64 bits, o within
	case l.inf == 0:
		sum = -1
	case len(l.digits) != len(o.digits):
		// both beyond 64 bits: the longer magnitude decides
		sum = -1
		if len(l.digits) > len(o.digits) {
			sum = 1
		}
	default:
		sum = strings.Compare(l.digits, o.digits)
	}
	switch sum {
	case 0:
		return "0", "", "", "", nil // the range ends at row -1
	case -1:
		return "", "", "", "", negativeLimit
	}
	// o+l beyond 64 bits; the digits of l stand for it in the 22003 error
	return "", "", l.digits, "", nil
}

// pageOverflow returns PostgreSQL's 22003 for a LIMIT or an OFFSET beyond
// 64 bits that the request keeps. A Range header replaces both (smoothdb
// does not intersect it with them), and maxRows caps the LIMIT.
func pageOverflow(parts *QueryParts, options *QueryOptions) error {
	if options.HasRange {
		return nil
	}
	if parts.limitHuge != "" && maxRows() <= 0 {
		return bigintOutOfRange(parts.limitHuge)
	}
	if parts.offsetHuge != "" {
		return bigintOutOfRange(parts.offsetHuge)
	}
	return nil
}

// bigintOutOfRange is the error PostgreSQL answers to a LIMIT or an OFFSET
// beyond 64 bits. smoothdb binds them as 64-bit integers, so it answers the
// same error without the round trip.
func bigintOutOfRange(value string) error {
	return &pgconn.PgError{Severity: "ERROR", Code: "22003",
		Message: `value "` + value + `" is out of range for type bigint`}
}

// isNonNegativeInt reports whether s is a base-10 non-negative 64-bit integer.
func isNonNegativeInt(s string) bool {
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n >= 0
}

type ParseError struct {
	msg     string // description of error
	message string // the message of PostgREST's body, when it differs from msg
	details string // the details of PostgREST's body
}

func (e ParseError) Error() string { return e.msg }

// Body returns the code, the message and the details of the error body.
// Every parse error of the query string is PGRST100 (QPError), the ones
// that only smoothdb has too. A parseFailure has PostgREST's message shape,
// with what went wrong in the details; another keeps its own message.
func (e *ParseError) Body() (code, message, details string) {
	if e.message != "" {
		return "PGRST100", e.message, e.details
	}
	return "PGRST100", e.msg, ""
}

// CodedParseError is a parse error that PostgREST answers with its own error
// code. The wrappers of ParseError leave it unchanged.
type CodedParseError struct {
	Msg  string
	Code string // the PostgREST code, such as PGRST123
}

func (e CodedParseError) Error() string { return e.Msg }

// parseFailure is a parse error in PostgREST's message shape (PGRST100):
// "failed to parse <what> (<input>)", then what went wrong.
func parseFailure(what, input, detail string) *ParseError {
	message := "failed to parse " + what + " (" + input + ")"
	return &ParseError{msg: message + ": " + detail, message: message, details: detail}
}

// wrapParseFailure puts a parse error of one parameter in PostgREST's message
// shape. Other errors and errors already in that shape pass unchanged.
func wrapParseFailure(err error, what, input string) error {
	if pe, ok := err.(*ParseError); ok && !strings.HasPrefix(pe.msg, "failed to parse ") {
		return parseFailure(what, input, pe.msg)
	}
	return err
}

// unexpectedToken describes input left after a complete expression.
func unexpectedToken(tok string) string {
	return "unexpected " + strconv.Quote(tok) + " expecting end of input"
}

// postgRestReservedWords are the parameter keys that are never a filter nor a
// function argument. Besides PostgREST's select, columns and on_conflict, the
// bare not and the jq extension are reserved here.
var postgRestReservedWords = map[string]struct{}{
	"select": {}, "columns": {}, "on_conflict": {}, "not": {},
	"jq": {}, "jq_args": {},
}

// postgRestReservedEmbeddable are the control keys that can be scoped to an
// embed path (order, x.order, x.y.order, not.or, x.not.or...): PostgREST
// reserves every key whose last dotted word is one of these.
var postgRestReservedEmbeddable = map[string]struct{}{
	"order": {}, "limit": {}, "offset": {}, "and": {}, "or": {},
}

// isReservedParameter reports whether the query key k is a control parameter
// rather than a filter or a function argument.
func isReservedParameter(k string) bool {
	if _, ok := postgRestReservedWords[k]; ok {
		return true
	}
	last := k
	if i := strings.LastIndexByte(k, '.'); i >= 0 {
		last = k[i+1:]
	}
	_, ok := postgRestReservedEmbeddable[last]
	return ok
}

// From https://github.com/PostgREST/postgrest/blob/main/src/PostgREST/Query/SqlFragment.hs
var postgRestParserOperators = map[string]string{
	"eq":         "=",
	"gte":        ">=",
	"gt":         ">",
	"lte":        "<=",
	"lt":         "<",
	"neq":        "<>",
	"like":       "LIKE",
	"ilike":      "ILIKE",
	"match":      "~",
	"imatch":     "~*",
	"in":         "IN",
	"is":         "IS",
	"cs":         "@>",
	"cd":         "<@",
	"ov":         "&&",
	"sl":         "<<",
	"sr":         ">>",
	"nxr":        "&<",
	"nxl":        "&>",
	"adj":        "-|-",
	"isdistinct": "IS DISTINCT FROM",
	"fts":        "@@",
	"plfts":      "@@",
	"phfts":      "@@",
	"wfts":       "@@",
	"not":        "", // just to be recognizable in filterParameters
	"start":      "", // recursive: base case seed (includes root)
	"after":      "", // recursive: base case seed (excludes root)
	"recurse":    "", // recursive: FK traversal
	"via":        "", // recursive: edge table for multi-table traversal
}

// isValidAggregateFunction checks if the given function name is a valid PostgREST aggregate function
func isValidAggregateFunction(fn string) bool {
	switch strings.ToLower(fn) {
	case "avg", "count", "max", "min", "sum":
		return true
	default:
		return false
	}
}

// castTypeRe matches a single-word type name, optionally schema-qualified and
// with one or more trailing array markers (e.g. int4, public.mytype, text[][]).
// It deliberately excludes quotes, spaces, commas and parentheses so a cast
// token cannot break out of the SELECT list — see isValidCastType.
var castTypeRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(\.[a-zA-Z_][a-zA-Z0-9_]*)?(\[\])*$`)

// multiWordCastTypes is the closed set of SQL-standard type names that contain
// spaces and are therefore rejected by castTypeRe but are legitimate cast
// targets. Anything outside this set with a space is refused.
var multiWordCastTypes = map[string]struct{}{
	"double precision":            {},
	"character varying":           {},
	"bit varying":                 {},
	"timestamp with time zone":    {},
	"timestamp without time zone": {},
	"time with time zone":         {},
	"time without time zone":      {},
}

// isValidCastType reports whether s is a syntactically valid cast target. A cast
// cannot be a bind parameter, so it is interpolated verbatim into the SQL; this
// is the gate that keeps that interpolation from becoming an injection sink.
func isValidCastType(s string) bool {
	if s == "" {
		return false
	}
	base := s
	for strings.HasSuffix(base, "[]") {
		base = strings.TrimSuffix(base, "[]")
	}
	if _, ok := multiWordCastTypes[strings.ToLower(base)]; ok {
		return true
	}
	return castTypeRe.MatchString(s)
}

// CheckQuery checks the schema of a request on table and parses its query
// string, with no SQL, and returns the first error. A write with an empty
// payload answers without the database, but PostgREST still refuses an
// unexposed schema (ApiRequest.hs, getSchema) and then a bad query string
// (Plan.hs, mutateReadPlan).
func CheckQuery(ctx context.Context, table string, filters Filters) error {
	if err := checkSchema(ctx); err != nil {
		return err
	}
	_, err := GetSmoothContext(ctx).RequestParser.parse(table, filters)
	return err
}

// checkAggregatesEnabled refuses an aggregate in fields, or in the fields of
// their embeddings, when the configuration disables aggregates. PostgREST
// answers PGRST123. It runs after the whole query string is parsed: a parse
// error comes first, as in PostgREST (Plan.hs, validateAggFunctions).
func checkAggregatesEnabled(fields []SelectField) error {
	if dbe == nil || dbe.config.AggregatesEnabled {
		return nil
	}
	for _, f := range fields {
		if f.aggregate != "" {
			return &CodedParseError{Msg: "Use of aggregate functions is not allowed", Code: "PGRST123"}
		}
		if f.relation != nil {
			if err := checkAggregatesEnabled(f.relation.fields); err != nil {
				return err
			}
		}
	}
	return nil
}

// isFtsOperator reports whether op is a full-text search operator, the
// operators that take a language: fts(english).
func isFtsOperator(op string) bool {
	switch op {
	case "fts", "plfts", "phfts", "wfts":
		return true
	}
	return false
}

// filterParameters checks the map of filters and skip the keys with this rationale:
// - they are not reserved words and
// - they do not have an operator prefixing their value
// It returns the skipped parameters.
func (p PostgRestParser) filterParameters(filters Filters) Filters {
	skipped := make(Filters)
	for k, vv := range filters {
		if !isReservedParameter(k) {
			var toRemove []int
			for i, v := range vv {
				// a filter needs the dot after its operator, as in PostgREST:
				// name=fts(english) is an argument
				prefix, _, dotted := strings.Cut(v, ".")
				if op, lang, ok := strings.Cut(prefix, "("); ok && strings.HasSuffix(lang, ")") && isFtsOperator(op) {
					// fts(english).word is a filter with a language
					prefix = op
				}
				if _, exists := postgRestParserOperators[prefix]; !exists || !dotted {
					skipped[k] = append(skipped[k], v)
					toRemove = append(toRemove, i)
				}
			}
			for i := len(toRemove) - 1; i >= 0; i-- {
				index := toRemove[i]
				vv = append(vv[:index], vv[index+1:]...)
			}
			if len(vv) == 0 {
				delete(filters, k)
			} else {
				filters[k] = vv
			}
		}
	}
	return skipped
}

// addToken appends a token, remembering if it was quoted in the source and
// where it ends there
func (p *PostgRestParser) addToken(t string, quoted bool, end int) {
	p.tokens = append(p.tokens, t)
	p.quoted = append(p.quoted, quoted)
	p.ends = append(p.ends, end)
}

// scanChunk is how many tokens fill scans ahead of the one asked for.
const scanChunk = 32

// scan splits the string s using the separators and
// skipping double quoted strings.
// Returns a slice of substrings and separators.
// sep is the set of single char separators.
// longSep is the set of multi char separators (put longest first!)
// As in PostgREST (pQuotedValue with notFollowedBy), a quote opens a quoted
// token only at the start of a token and the token must end at a separator,
// a space or the end: otherwise, or when unterminated, the quote is an
// ordinary character. A backslash escapes only inside quotes. The end offset
// of each token is recorded, so that a filter value can be read back verbatim
// from s (see rawValue).
// Tokens are scanned on demand (see fill): rawValue drops the tokens past a
// value and rescans from its end, and an eager scan would redo the rest of the
// source every time, quadratic in the length of a list.
func (p *PostgRestParser) scan(s string, sep string, longSep ...string) {
	// every source starts clean: tokens left unread by a previous parameter
	// must not leak into this one
	p.tokens = p.tokens[:0]
	p.quoted = p.quoted[:0]
	p.ends = p.ends[:0]
	p.cur = 0
	p.pastEnd = false
	p.src = s
	p.sep = sep
	p.longSep = longSep
	p.scanned = 0
}

// fill scans until there are n tokens, and a few more, or the source ends.
// Scanning stops only between tokens, where the scanner is in its initial
// state (not in a token, after a separator), so it resumes at p.scanned as a
// scan of the source from there would.
func (p *PostgRestParser) fill(n int) {
	if len(p.tokens) < n && p.scanned <= len(p.src) { // inlined fast path
		p.scanMore(n + scanChunk)
	}
}

// scanMore scans until there are n tokens or the source ends (see fill).
func (p *PostgRestParser) scanMore(n int) {
	s := p.src
	sep := p.sep
	longSep := p.longSep
	addToken := p.addToken
	var quot bool
	var qchar byte // the quote character that opened the quoted token
	var qstart int // and its offset
	var esc bool
	var normal []byte
	var quoted []byte
	var cur byte
	wasSep := true
	// endsToken reports whether a quoted token may end at the quote at i
	endsToken := func(i int) bool {
		if i+1 == len(s) || s[i+1] == ' ' || strings.IndexByte(sep, s[i+1]) >= 0 {
			return true
		}
		for _, lsep := range longSep {
			if strings.HasPrefix(s[i+1:], lsep) {
				return true
			}
		}
		return false
	}
outer:
	for i := p.scanned; i <= len(s); i++ {
		if !quot && len(normal) == 0 && len(p.tokens) >= n {
			p.scanned = i
			return
		}
		if i == len(s) {
			if !quot {
				break
			}
			// unterminated quote: rescan from it as an ordinary character
			quot, esc = false, false
			i = qstart
			normal = append(normal, s[i])
			wasSep = false
			continue
		}
		cur = s[i]
		if !quot { // normal
			if wasSep && cur == ' ' {
				continue
			}
			// Manage long separators
			for _, lsep := range longSep {
				l := len(lsep)
				if i+l > len(s) {
					continue
				}
				if strings.Compare(lsep, s[i:i+l]) == 0 {
					if len(normal) != 0 {
						addToken(string(normal), false, i)
						normal = nil
					}
					addToken(lsep, false, i+l)
					i += l - 1
					wasSep = true
					continue outer
				}
			}
			if (cur == '"' || cur == '\'') && len(normal) == 0 {
				quot = true
				qchar = cur
				qstart = i
				quoted = nil
				wasSep = false
			} else if strings.Contains(sep, string(cur)) {
				if len(normal) != 0 {
					addToken(string(normal), false, i)
					normal = nil
				}
				addToken(string(cur), false, i+1)
				wasSep = true
			} else {
				normal = append(normal, cur)
				wasSep = false
			}
		} else if !esc { // quoted
			if cur == qchar {
				quot = false
				if endsToken(i) {
					addToken(string(quoted), true, i+1)
					wasSep = true
				} else {
					// the quotes are ordinary characters: rescan from the opening
					// one (bounded: no quote opens again before the next separator,
					// so a region is rescanned at most twice)
					i = qstart
					normal = append(normal, s[i])
					wasSep = false
				}
			} else if cur == '\\' {
				esc = true
			} else {
				quoted = append(quoted, cur)
			}
		} else { // escaped
			esc = false
			quoted = append(quoted, cur)
		}
	}
	if len(normal) != 0 {
		addToken(string(normal), false, len(s))
	}
	p.scanned = len(s) + 1 // done
}

// next returns the next token and advances the cursor.
// It returns an empty string if it is at the end.
func (p *PostgRestParser) next() string {
	p.fill(p.cur + 1)
	if p.cur == len(p.tokens) {
		p.pastEnd = true
		return ""
	}
	t := p.tokens[p.cur]
	p.cur++
	p.pastEnd = false
	return t
}

// nextQuoted returns the next token and whether it was quoted in the source,
// advancing the cursor.
func (p *PostgRestParser) nextQuoted() (string, bool) {
	p.fill(p.cur + 1)
	if p.cur == len(p.tokens) {
		p.pastEnd = true
		return "", false
	}
	t := p.tokens[p.cur]
	q := p.quoted[p.cur]
	p.cur++
	p.pastEnd = false
	return t, q
}

// back undoes the last next. A next at the end of input did not move the
// cursor, so its back does not move it either.
func (p *PostgRestParser) back() {
	if p.pastEnd {
		p.pastEnd = false
		return
	}
	if p.cur != 0 {
		p.cur--
	}
}

// atEnd reports whether every token of the source was consumed.
func (p *PostgRestParser) atEnd() bool {
	p.fill(p.cur + 1)
	return p.cur == len(p.tokens)
}

// isSeparator reports whether tok, unquoted, is a separator of the source
// scanned last rather than a name.
func (p *PostgRestParser) isSeparator(tok string) bool {
	if len(tok) == 1 && strings.IndexByte(p.sep, tok[0]) >= 0 {
		return true
	}
	return slices.Contains(p.longSep, tok)
}

// lookAhead returns the next token _without_ advancing the cursor.
// It returns an empty string if it is at the end.
func (p *PostgRestParser) lookAhead() string {
	p.fill(p.cur + 1)
	if p.cur == len(p.tokens) {
		return ""
	}
	return p.tokens[p.cur]
}

// reset reinitializes the parser
func (p *PostgRestParser) reset() {
	p.src = ""
	p.sep = ""
	p.longSep = nil
	p.tokens = nil
	p.quoted = nil
	p.ends = nil
	p.scanned = 0
	p.cur = 0
	p.pastEnd = false
	p.depth = 0
}

// General grammar:
// (should see this, discovered later:
// https://github.com/PostgREST/postgrest-docs/issues/228#issuecomment-346981443)
//
// Filter := Select | Order | Limit | Offset | Where
//
// Field := <name> (( '->' | '->>' ) <member>)*
//
// Select := SelectList
// SelectList := SelectItem (',' SelectItem)*
// SelectItem := SelectField | SelectTable '(' SelectList ')'
// SelectField := [<label> ':'] Field ['.' <aggregate> '()'] ["::" <cast>]
// SelectTable := [<label> ':'] Field
//
// Order := OrderItem (',' OrderItem)*
// OrderItem := Field ['.' ("asc" | "desc")] ['.' ("nullsfirst" | "nullslast")]
//
// Cond := CondName | CondBool
// CondName := Field '.' OpValue
// OpValue :=  ["not" ‘.’] <op> ‘.’ Values
// CondBool := BoolOp CondList
// BoolOp := ["not" '.'] ("and" | "or")
// CondList := ’(‘ Cond (‘,’ Cond)+ ‘)’
// Values := Value | ValueList
// ValueList := '(' Value (',' Value)* ')'

func (p *PostgRestParser) field(mayHaveTable bool, mayBeEmpty bool) (f Field, err error) {
	token, quoted := p.nextQuoted()
	if token == "" && quoted {
		// a quoted empty name ("") names no column; a filter on it must
		// never pass for a boolean node, which has no field
		return f, &ParseError{msg: "field name expected, found an empty name"}
	}
	if token == "" {
		if mayBeEmpty {
			token = "*"
		} else {
			return f, &ParseError{msg: "field expected"}
		}
	} else if !quoted && p.isSeparator(token) {
		return f, &ParseError{msg: "field expected, found " + strconv.Quote(token)}
	}
	if mayHaveTable {
		// tables
		var lastTable string
		for p.lookAhead() == "." {
			lastTable = token
			f.relPath = append(f.relPath, lastTable)
			p.next()
			token = p.next()
		}
		if lastTable != "" {
			f.tablename = lastTable
		}
	}
	f.name = token
	token = p.lookAhead()
	for token == "->>" || token == "->" {
		f.jsonPath += token
		p.next()
		token = p.next()
		if token == "" {
			return f, &ParseError{msg: "json path member expected"}
		}
		if _, err = strconv.Atoi(token); err == nil {
			f.jsonPath += token
		} else {
			f.jsonPath += quoteLit(token)
			f.last = token
		}
		token = p.lookAhead()
	}
	if f.jsonPath != "" && f.last == "" {
		f.last = f.name
	}
	return f, nil
}

// castType reads the type after "::". The dot separates in a select, so a
// schema-qualified type (public.mytype) arrives as several tokens: they are
// joined, unless the dot starts an aggregate (field::int4.sum()).
func (p *PostgRestParser) castType() (string, error) {
	cast, quoted := p.nextQuoted()
	if cast == "" || (!quoted && p.isSeparator(cast)) {
		return "", &ParseError{msg: "cast type expected after '::'"}
	}
	for p.lookAhead() == "." {
		next := p.cur + 1
		p.fill(next + 2)
		if next >= len(p.tokens) {
			break
		}
		name := p.tokens[next]
		if isValidAggregateFunction(name) && next+1 < len(p.tokens) && p.tokens[next+1] == "()" {
			break
		}
		p.next() // the dot
		cast += "." + p.next()
	}
	return cast, nil
}

// SELECT
func (p *PostgRestParser) parseSelect(s string) ([]SelectField, error) {
	p.scan(s, selectSeparators, selectLongSeparators...)
	fields, err := p.selectList(nil)
	if err != nil {
		return nil, wrapParseFailure(err, "select parameter", s)
	}
	// selectList stops at the first token that cannot continue the list: what
	// is left is not part of any select item and must not be dropped silently
	if !p.atEnd() {
		return nil, parseFailure("select parameter", s, unexpectedToken(p.lookAhead()))
	}
	return fields, nil
}

const selectSeparators = ".,():!"

var selectLongSeparators = []string{"->>", "->", "::", "...", "()"}

// isSelectSeparator reports whether an unquoted token of the select is a
// separator rather than a name.
func isSelectSeparator(tok string) bool {
	if len(tok) == 1 && strings.Contains(selectSeparators, tok) {
		return true
	}
	return slices.Contains(selectLongSeparators, tok)
}

func (p *PostgRestParser) selectList(rel *SelectRelation) (selectFields []SelectField, err error) {
	selectFields, err = p.selectItem(rel)
	if err != nil {
		return nil, err
	}
	for p.lookAhead() == "," {
		p.next() // consume the comma
		if p.atEnd() {
			return nil, &ParseError{msg: "select item expected after ','"}
		}
		fields, err := p.selectItem(rel)
		if err != nil {
			return nil, err
		}
		selectFields = append(selectFields, fields...)
	}
	return selectFields, nil
}

func (p *PostgRestParser) selectItem(rel *SelectRelation) (selectFields []SelectField, err error) {
	var label, cast, aggCast, fk, aggregate string
	var spread, inner bool
	var explicitLabel bool
	var field Field
	token, quoted := p.nextQuoted()
	if token == "" {
		if quoted {
			// a quoted empty name ("") is not the end of the list
			return nil, &ParseError{msg: "field name expected, found an empty name"}
		}
		return nil, nil
	}
	if token == "..." {
		spread = true
		token = p.next()
	}

	// Check if we have a label (identifier followed by ':')
	if p.lookAhead() == ":" {
		label = token
		explicitLabel = true
		p.next() // consume ':'
		if p.atEnd() {
			return nil, &ParseError{msg: "field expected after the label " + strconv.Quote(label)}
		}
		token = p.next() // get the next token after ':'
	}

	// Check for standalone aggregate functions like count(), sum(), etc.
	if isValidAggregateFunction(token) && p.lookAhead() == "()" {
		// This is a standalone aggregate function without field
		p.next() // consume the ()
		aggregate = strings.ToUpper(token)
		// For standalone aggregates, use * as the field
		field = Field{name: "*"}
		if label == "" {
			label = strings.ToLower(token)
		}
	} else {
		// Not a standalone aggregate, put the token back and parse as field
		p.back()
		field, err = p.field(false, true)
		if err != nil {
			return nil, err
		}
		if label == "" {
			label = field.last
		}

		// Check for field cast before aggregate: field::cast.aggregate()
		if p.lookAhead() == "::" {
			p.next() // consume ::
			if cast, err = p.castType(); err != nil {
				return nil, err
			}
		}

		// Check for aggregate function: field.avg(), field.sum(), etc.
		if p.lookAhead() == "." {
			next := p.cur + 1
			p.fill(next + 2)
			if next < len(p.tokens) {
				// Check if we have: . <function> ()
				aggFunc := p.tokens[next]
				if isValidAggregateFunction(aggFunc) && next+1 < len(p.tokens) && p.tokens[next+1] == "()" {
					p.next() // consume the dot
					p.next() // consume the aggregate function
					p.next() // consume the ()
					aggregate = strings.ToUpper(aggFunc)
					// Set default label to aggregate function name if no explicit label was provided
					if !explicitLabel {
						label = strings.ToLower(aggFunc)
					}
				}
			}
		}
	}

	// Check for aggregate cast after aggregate function: field.sum()::cast
	if p.lookAhead() == "::" {
		p.next() // consume ::
		if aggregate != "" {
			// This is an aggregate cast
			aggCast, err = p.castType()
		} else {
			// This is a field cast (fallback case)
			cast, err = p.castType()
		}
		if err != nil {
			return nil, err
		}
	}
	// Casts are interpolated verbatim into the SQL (they cannot be bind
	// parameters), so reject anything that is not a valid type name before it
	// can reach the query builder.
	if cast != "" && !isValidCastType(cast) {
		return nil, &ParseError{msg: "invalid cast type: " + cast}
	}
	if aggCast != "" && !isValidCastType(aggCast) {
		return nil, &ParseError{msg: "invalid cast type: " + aggCast}
	}
	// Embed parameters, as PostgREST's pEmbedParams reads them: up to two
	// '!' parameters in either order, each a join modifier (inner, left) or
	// a hint. The hint is the first hint and the join the first modifier;
	// a second hint or a second modifier is ignored (rel!hint!inner,
	// rel!inner!hint, rel!inner!left is inner).
	var hintSeen, joinSeen bool
	for n := 0; p.lookAhead() == "!"; n++ {
		if n == 2 {
			return nil, &ParseError{msg: "unexpected '!' after the embed parameters of " + strconv.Quote(field.name)}
		}
		p.next()
		param, quoted := p.nextQuoted()
		if !quoted && (param == "inner" || param == "left") {
			if !joinSeen {
				inner = param == "inner"
				joinSeen = true
			}
			continue
		}
		if param == "" || (!quoted && isSelectSeparator(param)) {
			return nil, &ParseError{msg: "embed hint expected after '!'"}
		}
		if !hintSeen {
			fk = param
			hintSeen = true
		}
	}
	if p.lookAhead() != "(" && p.lookAhead() != "()" {
		// field

		if spread {
			return nil, &ParseError{msg: "cannot use the spread operator on fields"}
		}
		if rel != nil {
			field.tablename = rel.name
		}
		if field.name != "," {
			selectFields = append(selectFields, SelectField{field, label, cast, aggregate, aggCast, nil})
		} else {
			p.back()
		}
	} else {
		// table

		// Consume the opening parenthesis
		parenToken := p.next()
		isEmptyParens := false

		// Handle the case where we have "()" as a single token (empty relationship)
		if parenToken == "()" {
			isEmptyParens = true
		} else if parenToken != "(" {
			return nil, &ParseError{msg: "'(' expected"}
		}

		if cast != "" {
			return nil, &ParseError{msg: "table cannot have cast"}
		}
		if aggregate != "" {
			return nil, &ParseError{msg: "table cannot have aggregate function"}
		}
		var parent string
		if rel != nil {
			parent = rel.name
		}
		newrel := &SelectRelation{field.name, parent, spread, inner, fk, nil}

		if !isEmptyParens && p.lookAhead() != ")" {
			newrel.fields, err = p.selectList(newrel)
			if err != nil {
				return nil, err
			}
		}

		// Consume closing parenthesis only if we consumed a separate ( token
		if parenToken == "(" {
			if p.next() != ")" {
				return nil, &ParseError{msg: ") expected"}
			}
		}

		selectFields = append(selectFields, SelectField{label: label, aggregate: "", relation: newrel})
	}
	return selectFields, nil
}

// COLUMNS
func (p *PostgRestParser) parseColumns(s string) ([]string, error) {
	return p.parseNameList("columns parameter", s)
}

// CONFLICTS
func (p *PostgRestParser) parseConflicts(s string) ([]string, error) {
	return p.parseNameList("on_conflict parameter", s)
}

// parseNameList parses a list of column names separated by commas, as
// PostgREST's pColumns: at least one name, and no empty name.
func (p *PostgRestParser) parseNameList(what, s string) ([]string, error) {
	var names []string
	p.scan(s, ",")
	for {
		name, quoted := p.nextQuoted()
		if name == "" || (!quoted && name == ",") {
			detail := "field name expected"
			if !quoted && name == "," {
				detail = "unexpected \",\" expecting field name"
			} else if p.pastEnd {
				detail = "unexpected end of input expecting field name"
			}
			return nil, parseFailure(what, s, detail)
		}
		names = append(names, name)
		if p.atEnd() {
			return names, nil
		}
		if tok := p.next(); tok != "," {
			return nil, parseFailure(what, s, "unexpected "+strconv.Quote(tok)+" expecting \",\" or end of input")
		}
	}
}

// ORDER
func (p *PostgRestParser) parseOrderCondition(table, o string) (fields []OrderField, err error) {
	fields, err = p.orderList(table, o)
	if err != nil {
		return nil, wrapParseFailure(err, "order", o)
	}
	// PostgREST ends every term at ',' or at the end of input (pEnd)
	if !p.atEnd() {
		return nil, parseFailure("order", o, "unexpected "+strconv.Quote(p.lookAhead())+" expecting \",\" or end of input")
	}
	return fields, nil
}

func (p *PostgRestParser) orderList(table, o string) (fields []OrderField, err error) {
	var value1, value2 string
	p.reset()
	p.scan(o, ".,()", "->>", "->")

	token := p.lookAhead()
	if token == "" {
		return nil, &ParseError{msg: "order fields expected"}
	}
	for {
		field, err := p.field(false, false)
		if err != nil {
			return nil, err
		}

		// Check for related order syntax: relation(field)
		var relation string
		if p.lookAhead() == "(" {
			p.next() // consume (
			relation = field.name
			field, err = p.field(false, false)
			if err != nil {
				return nil, err
			}
			if p.lookAhead() != ")" {
				return nil, &ParseError{msg: "')' expected"}
			}
			p.next() // consume )
		}

		field.tablename = table
		value1 = ""
		value2 = ""
		if p.lookAhead() == "." {
			p.next()
			value1 = p.next()
		}
		if p.lookAhead() == "." {
			p.next()
			value2 = p.next()
		}
		if value1 != "" &&
			value1 != "asc" && value1 != "desc" && value1 != "nullsfirst" && value1 != "nullslast" {
			return nil, &ParseError{msg: "asc, desc, nullsfirst or nullslast expected"}
		}
		if value2 != "" &&
			value2 != "asc" && value2 != "desc" && value2 != "nullsfirst" && value2 != "nullslast" {
			return nil, &ParseError{msg: "asc, desc, nullsfirst or nullslast expected"}
		}

		descending := false
		invertNulls := false
		if value1 == "desc" || value2 == "desc" {
			descending = true
		}
		if descending && (value1 == "nullslast" || value2 == "nullslast") ||
			!descending && (value1 == "nullsfirst" || value2 == "nullsfirst") {
			invertNulls = true
		}
		fields = append(fields,
			OrderField{field: field, relation: relation, descending: descending, invertNulls: invertNulls})
		if p.lookAhead() != "," {
			break
		}
		p.next()

	}
	return fields, nil
}

// WHERE

// isBooleanOp returns true if op is one of "and", "or", "not.and", "not.or"
func isBooleanOp(op string) bool {
	return op == "and" || op == "or" || op == "not.and" || op == "not.or"
}

// isBooleanOpStrict returns true if op is one of "and", "or", "not"
func isBooleanOpStrict(op string) bool {
	return op == "and" || op == "or" || op == "not"
}

// logicOpToken returns tok without its trailing spaces when the rest is "and"
// or "or". The scanner drops the spaces after a separator only, and PostgREST
// accepts spaces between a logic operator and its parenthesis: "and (a.eq.1)".
func logicOpToken(tok string) string {
	if t := strings.TrimRight(tok, " "); t == "and" || t == "or" {
		return t
	}
	return tok
}

// hasBooleanOp returns true if op ends with "and", "or"
func hasBooleanOp(op string) bool {
	return op == "and" || op == "or" || strings.HasSuffix(op, ".and") || strings.HasSuffix(op, ".or")
}

func (p *PostgRestParser) scanWhereCondition(k, v string) {
	p.reset()
	if hasBooleanOp(k) {
		if isBooleanOp(k) {
			v = k + v
		} else {
			// a hack to recognize boolean operators more easily in case of "embedded filters"
			v = "__boolean_later__." + k + v
		}
	} else {
		v = k + "=" + v
	}
	p.scan(v, "=.,()[]{}:", "->>", "->")
}

func (p *PostgRestParser) parseWhereCondition(mainTable, key, value string, root *WhereConditionNode) error {
	p.scanWhereCondition(key, value)
	err := p.cond(mainTable, root)
	if hasBooleanOp(key) {
		if err != nil {
			return wrapParseFailure(err, "logic tree", value)
		}
		if !p.atEnd() {
			return parseFailure("logic tree", value, unexpectedToken(p.lookAhead()))
		}
		return nil
	}
	if err != nil {
		return wrapParseFailure(err, "filter", value)
	}
	// a plain value runs to the end; a list (in, any/all) must end there too
	if !p.atEnd() {
		return parseFailure("filter", value, unexpectedToken(p.lookAhead()))
	}
	return nil
}

func (p *PostgRestParser) completeIfFloat() string {
	// @@ should test if the current token is a number
	if p.lookAhead() == "." {
		return p.next() + p.next()
	}
	return ""
}

// rawValue returns the source text that follows the last consumed token, up
// to the first byte in stop or to the end of the source when stop is empty,
// and moves the cursor past the tokens it covers. A plain filter value is read
// this way: verbatim, whatever the scanner made of its dots, commas, colons,
// quotes or spaces.
func (p *PostgRestParser) rawValue(stop string) string {
	var start int
	if p.cur > 0 {
		start = p.ends[p.cur-1]
	}
	end := len(p.src)
	if i := strings.IndexAny(p.src[start:], stop); i >= 0 {
		end = start + i
	}
	for p.fill(p.cur + 1); p.cur < len(p.tokens) && p.ends[p.cur] <= end; p.fill(p.cur + 1) {
		p.cur++
	}
	if p.cur < len(p.tokens) && p.quoted[p.cur] {
		// The value ends inside a quoted token: the scanner opened it at a
		// quote that followed a separator, but a quote inside a value is an
		// ordinary character (PostgREST pListElement: a quote only opens at
		// the start of an element), so the stop byte it swallowed separates.
		// in.(a."b,c",d) is a."b, c", d. Rescan from the stop byte.
		p.tokens = p.tokens[:p.cur]
		p.quoted = p.quoted[:p.cur]
		p.ends = p.ends[:p.cur]
		p.scanned = end
	}
	return p.src[start:end]
}

// atValueEnd reports whether the last consumed token is followed by the end
// of the source or by one of the stop bytes.
func (p *PostgRestParser) atValueEnd(stop string) bool {
	end := p.ends[p.cur-1]
	return end == len(p.src) || strings.IndexByte(stop, p.src[end]) >= 0
}

// skipSpaces moves the start of the next value past the spaces that follow
// the last consumed token (the lexeme after the parenthesis of a list in
// PostgREST).
func (p *PostgRestParser) skipSpaces() {
	end := p.ends[p.cur-1]
	for end < len(p.src) && (p.src[end] == ' ' || p.src[end] == '\t') {
		end++
	}
	p.ends[p.cur-1] = end
}

// quoteJsonString returns s as a double-quoted JSON string literal,
// escaping embedded quotes and backslashes
func quoteJsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' || c == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	b.WriteByte('"')
	return b.String()
}

// jsonPathIsJsonTyped returns true if the json path produces a json value,
// ie its last extraction operator is -> and not ->>
func jsonPathIsJsonTyped(path string) bool {
	return strings.LastIndex(path, "->") != strings.LastIndex(path, "->>")
}

// value parses one filter value and appends it to node.values. stop is the
// set of bytes that end the value: none for a top-level filter, whose value
// runs to the end of the parameter as in PostgREST (pSingleVal), the
// separators inside in.(), any/all lists and logic trees (pListElement,
// pLogicSingleVal). A quoted value or a bracketed literal (range, composite,
// array, JSON) is recognized only when it spans the whole value; anything
// else is taken verbatim from the source, so the dots, commas, colons, quotes
// and spaces inside a value survive. Unquoting a top-level value is a
// deliberate smoothdb leniency: PostgREST takes the quotes literally there
// and only unquotes inside lists and logic trees.
func (p *PostgRestParser) value(node *WhereConditionNode, stop string) error {
	start := p.cur
	vstart := p.ends[p.cur-1] // where the value begins in the source
	if strings.Contains(stop, "}") && p.atValueEnd(stop) {
		// eq(any).{}
		return &ParseError{msg: "value expected"}
	}
	token, quoted := p.nextQuoted()
	value := token
	literal := false // a quoted value or a bracketed literal spanning the whole value
	level := 0
	if !quoted && (token == "(" || token == "[") { // Range, Composite or JSON array
		level = 1
		for level > 0 {
			token, quoted := p.nextQuoted()
			if quoted {
				token = quoteJsonString(token)
			} else if token == "(" || token == "[" {
				level++
			} else if token == ")" || token == "]" {
				level--
			} else if token == "" {
				break
			}
			value += token
			value += p.completeIfFloat()
		}
		literal = level == 0
	} else if !quoted && token == "{" { // Arrays or JSON Object
		level = 1
		for level > 0 {
			token, quoted := p.nextQuoted()
			if quoted {
				token = quoteJsonString(token)
			} else if token == "{" {
				level++
			} else if token == "}" {
				level--
			} else if token == "" {
				break
			} else if token == "true" || token == "false" || token == "null" {
				// bare JSON literals stay bare
			} else if unicode.IsLetter(rune(token[0])) {
				token = quoteJsonString(token)
			}
			value += token
			value += p.completeIfFloat()
		}
		literal = level == 0
	} else if quoted {
		literal = true
	}
	// a literal spans the whole value: from its beginning (the scanner skips
	// the spaces after a separator) to a stop byte or the end
	if literal && (p.src[vstart] == ' ' || !p.atValueEnd(stop)) {
		literal = false
	}
	if !literal {
		// plain value, verbatim
		p.cur = start
		quoted = false
		value = p.rawValue(stop)
	}
	if node.operator == "IS" {
		// PostgREST parses the operand of IS as a grammar token (pIsVal): one of
		// five keywords, in any case, never quoted. The whole operand must be a
		// keyword: PostgREST matches it by prefix (its parser does not check for
		// the end of input), so is.null.x and is.nullx pass as IS NULL there;
		// smoothdb refuses them. The keyword is the only operand written into
		// the SQL; every other operand is bound (see whereClause).
		lvalue := strings.ToLower(value)
		if quoted || (lvalue != "null" && lvalue != "true" && lvalue != "false" &&
			lvalue != "unknown" && lvalue != "not_null") {
			return &ParseError{msg: "IS operator requires null, not_null, true, false or unknown"}
		}
		value = lvalue
	} else if quoted {
		// on json-typed paths (ending with ->) quoted values must stay JSON strings
		if jsonPathIsJsonTyped(node.field.jsonPath) {
			value = quoteJsonString(value)
		}
	} else if !literal && node.opModifier != "" && strings.EqualFold(strings.Trim(value, " \t\n\r\v\f"), "null") {
		// PostgREST binds an any/all list as one array literal, where an
		// unquoted null is a NULL element; the array parser ignores the ASCII
		// whitespace around it (arrayfuncs.c), not a Unicode space
		node.nullAt = append(node.nullAt, len(node.values))
	}
	// '*' is the URL-friendly stand-in for the LIKE/ILIKE wildcard; leave it
	// literal for every other operator.
	if node.operator == "LIKE" || node.operator == "ILIKE" {
		value = strings.ReplaceAll(value, "*", "%")
	}
	node.values = append(node.values, value)
	return nil
}

func (p *PostgRestParser) booleanOp(table string, node *WhereConditionNode) (err error) {
	token := p.next()
	if token == "not" {
		node.not = true
		if p.next() != "." {
			return &ParseError{msg: "'.' expected"}
		}
		token = p.next()
	}
	token = logicOpToken(token)
	if token != "and" && token != "or" {
		return &ParseError{msg: "boolean operator expected"}
	}
	node.operator = strings.ToUpper(token)
	if p.next() != "(" {
		return &ParseError{msg: "'(' expected"}
	}
	err = p.cond(table, node)
	if err != nil {
		return err
	}
	token = p.next()
	for token == "," {
		err = p.cond(table, node)
		if err != nil {
			return err
		}
		token = p.next()
	}
	if token != ")" {
		return &ParseError{msg: "')' expected"}
	}
	return nil
}

func (p *PostgRestParser) cond(mainTable string, parent *WhereConditionNode) (err error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxFilterDepth {
		return &ParseError{msg: "filter nesting too deep"}
	}
	p.nodes++
	node := &WhereConditionNode{id: p.nodes}
	token := p.lookAhead()
	if token == "__boolean_later__" {
		// here we know that the sequence is something like "__boolean_later__.(table.)*[not.](and|or)"
		p.next() // boolean_later
		p.next() // dot
		var boolOpTable []string
		for { // see if we have "embedded resources" (eg table.or etc)
			token = p.lookAhead()
			if isBooleanOpStrict(logicOpToken(token)) {
				break
			}
			boolOpTable = append(boolOpTable, p.next())
			if token = p.next(); token != "." {
				return &ParseError{msg: "'.' expected"}
			}
		}
		if len(boolOpTable) == 0 {
			boolOpTable = append(boolOpTable, mainTable)
		}
		table := boolOpTable[len(boolOpTable)-1]
		node.field.tablename = table
		node.field.relPath = boolOpTable
		err = p.booleanOp(table, node)
		if err != nil {
			return err
		}

	} else if isBooleanOpStrict(logicOpToken(token)) {
		// a nested and/or belongs to the embed of its parent, as a leaf does:
		// without the path, x.and=(and(...)) left the inner filters to no level
		node.field.tablename = mainTable
		if parent.field.tablename != "" {
			node.field.tablename = parent.field.tablename
			node.field.relPath = parent.field.relPath
		}
		err = p.booleanOp(node.field.tablename, node)
		if err != nil {
			return err
		}
	} else {
		var mayHaveTable bool
		var nextSep string
		if parent.isRootNode() {
			mayHaveTable = true
			nextSep = "="
		} else {
			mayHaveTable = false
			nextSep = "."
		}
		node.field, err = p.field(mayHaveTable, false)
		if err != nil {
			return err
		}
		if node.field.tablename == "" {
			if parent.field.tablename != "" {
				node.field.tablename = parent.field.tablename
				node.field.relPath = parent.field.relPath
			} else {
				node.field.tablename = mainTable
			}
		}
		if p.next() != nextSep {
			return &ParseError{msg: "'=' expected"}
		}
		token = p.next()
		if token == "not" {
			node.not = true
			if p.next() != "." {
				return &ParseError{msg: "'.' expected"}
			}
			token = p.next()
		}
		op, ok := postgRestParserOperators[token]
		// the keywords with an empty operator (not, start, ...) are no operator:
		// a node without one is taken for a container by the WHERE builder
		if !ok || op == "" {
			return &ParseError{msg: "valid sql operator expected"}
		}
		node.operator = op
		node.opSource = token
		token = p.next()
		if token == "(" {
			if op == "@@" {
				// FTS operator arguments: fts(english)
				for {
					node.opArgs = append(node.opArgs, p.next())
					token = p.next()
					if token != "," {
						break
					}
				}
				if token != ")" {
					return &ParseError{msg: "')' expected"}
				}
				token = p.next()
			} else {
				// Operator modifier: like(any), eq(all), etc.
				mod := p.next()
				if mod != "any" && mod != "all" {
					return &ParseError{msg: "'any' or 'all' expected"}
				}
				node.opModifier = mod
				if p.next() != ")" {
					return &ParseError{msg: "')' expected"}
				}
				token = p.next()
			}
		}
		if token != "." {
			return &ParseError{msg: "'.' expected"}
		}
		// value
		if node.operator == "IN" {
			if p.next() != "(" {
				return &ParseError{msg: "'(' expected"}
			}
			p.skipSpaces()
			for {
				err = p.value(node, ",)")
				if err != nil {
					return err
				}
				token = p.next()
				if token != "," {
					break
				}
			}
			if token != ")" {
				return &ParseError{msg: "')' expected"}
			}
			if len(node.values) == 1 && node.values[0] == "" { // in.() is the empty set
				node.values = nil
			}
		} else if node.opModifier != "" {
			// Parse {v1,v2,...} for any/all modifiers
			if p.next() != "{" {
				return &ParseError{msg: "'{' expected"}
			}
			for {
				err = p.value(node, ",}")
				if err != nil {
					return err
				}
				token = p.next()
				if token != "," {
					break
				}
			}
			if token != "}" {
				return &ParseError{msg: "'}' expected"}
			}
		} else {
			// a top-level value runs to the end of the parameter (PostgREST
			// pSingleVal); inside a logic tree it ends at the next separator
			// (pLogicSingleVal)
			stop := ",)"
			if parent.isRootNode() {
				stop = ""
			}
			err = p.value(node, stop)
			if err != nil {
				return err
			}
		}
	}
	parent.children = append(parent.children, node)
	return nil
}

// QUERY
func (p PostgRestParser) parse(mainTable string, filters Filters) (parts *QueryParts, err error) {
	// The source name is schema-qualified and quoted by splitting on dots
	// (see normalize/quoteParts), so a dotted segment in the URL would reach
	// Postgres as extra qualified names: doc.derived.member_choices became
	// "public"."doc"."derived"."member_choices" and failed with 42601 as a 500,
	// after a prepare, a query and a rollback. Refuse it here, before any SQL.
	if strings.Contains(mainTable, ".") {
		return nil, &ParseError{msg: "invalid source name " + strconv.Quote(mainTable) +
			": a table or function name cannot contain a dot; select the schema with the Accept-Profile or Content-Profile header"}
	}
	parts = &QueryParts{}

	// SELECT
	var sel string
	if selectFilters, ok := filters["select"]; ok {
		for i, csFields := range selectFilters {
			if i != 0 {
				sel += ","
			}
			sel += csFields
		}
		delete(filters, "select")
		parts.selectFields, err = p.parseSelect(sel)
		if err != nil {
			return nil, err
		}
	}

	// COLUMNS
	// columns=c1,c2,c3
	var columns string
	if columnsFilters, ok := filters["columns"]; ok {
		for i, cFields := range columnsFilters {
			if i != 0 {
				columns += ","
			}
			columns += cFields
		}
		delete(filters, "columns")
		parts.columnFields = make(map[string]struct{})
		parsedColumns, err := p.parseColumns(columns)
		if err != nil {
			return nil, err
		}
		for _, c := range parsedColumns {
			parts.columnFields[c] = struct{}{}
		}
	}

	// ON CONFLICT
	// on_conflict=c1,c2,c3
	var onconflict string
	if conflictFilters, ok := filters["on_conflict"]; ok {
		for i, cFields := range conflictFilters {
			if i != 0 {
				onconflict += ","
			}
			onconflict += cFields
		}
		delete(filters, "on_conflict")
		parts.conflictFields = make(map[string]struct{})
		parsedConflicts, err := p.parseConflicts(onconflict)
		if err != nil {
			return nil, err
		}
		for _, c := range parsedConflicts {
			parts.conflictFields[c] = struct{}{}
		}
	}

	// JQ
	// jq=<program>&jq_args=<json object> are carried on QueryOptions
	// (see getQueryOptions); remove them so they don't become WHERE conditions
	delete(filters, "jq")
	delete(filters, "jq_args")

	// ORDER
	// order=f1,f2.asc,f3.desc.nullslast
	// An embedded order (x.order, x.y.order) is keyed by its embed path, as a
	// filter is: the table name alone cannot tell a self-referencing embed
	// from its parent.
	for k, v := range filters {
		var order, table string
		var relPath []string
		if k == "order" {
			table = mainTable
		} else if strings.HasSuffix(k, ".order") {
			relPath = strings.Split(strings.TrimSuffix(k, ".order"), ".")
			table = relPath[len(relPath)-1]
		} else {
			continue
		}
		for i, oFields := range v {
			if i != 0 {
				order += ","
			}
			order += oFields
		}
		fields, err := p.parseOrderCondition(table, order)
		if err != nil {
			return nil, err
		}
		for i := range fields {
			fields[i].field.relPath = relPath
		}
		parts.orderFields = append(parts.orderFields, fields...)
		delete(filters, k)
	}

	// LIMIT and OFFSET
	// limit=100&offset=50
	if parts.limit, parts.offset, parts.limitHuge, parts.offsetHuge, err = pageRange(filters); err != nil {
		return nil, err
	}

	// RECURSIVE
	// id=start.5&manager_id=recurse.3
	var recInfo *RecursiveInfo
	for k, vv := range filters {
		for _, v := range vv {
			prefix, rest, ok := strings.Cut(v, ".")
			if !ok {
				if v == "recurse" || v == "recurse!up" {
					// recurse without depth value — treat as "all". The "!up" hint reverses
					// the walk to follow the FK toward ancestors (single-table only); mirrors
					// the via!both grammar.
					if recInfo == nil {
						recInfo = &RecursiveInfo{MaxDepth: -1}
					}
					if recInfo.RecurseField != "" {
						return nil, &ParseError{msg: "only one 'recurse' operator is allowed"}
					}
					recInfo.RecurseField = k
					recInfo.RecurseUp = (v == "recurse!up")
				} else if (strings.HasPrefix(v, "via(") || strings.HasPrefix(v, "via!")) && strings.HasSuffix(v, ")") {
					// via(from_col,to_col) — directed (default)
					// via!both(from_col,to_col) — undirected (follow edges either way).
					// The "!dir" hint mirrors the embed grammar relationship!fk(cols).
					// Reverse-only traversal needs no hint: swap the columns, via(to,from).
					if recInfo == nil {
						recInfo = &RecursiveInfo{MaxDepth: -1}
					}
					if recInfo.ViaTable != "" {
						return nil, &ParseError{msg: "only one 'via' operator is allowed"}
					}
					open := strings.IndexByte(v, '(')
					if open < 0 { // via!x) ends in ")" but opens no list
						return nil, &ParseError{msg: "via requires two columns: via(from_col,to_col)"}
					}
					if head := v[:open]; head != "via" {
						if head[len("via!"):] != "both" {
							return nil, &ParseError{msg: "via direction must be 'both': via!both(from_col,to_col)"}
						}
						recInfo.ViaBidirectional = true
					}
					args := v[open+1 : len(v)-1] // strip "via(" / "via!both(" prefix and ")"
					cols := strings.SplitN(args, ",", 2)
					if len(cols) != 2 || cols[0] == "" || cols[1] == "" {
						return nil, &ParseError{msg: "via requires two columns: via(from_col,to_col)"}
					}
					// the via table is quoted by splitting on dots, like the
					// main table (see parse): a dotted key would name a
					// relation outside the request schema
					if strings.Contains(k, ".") {
						return nil, &ParseError{msg: "invalid via table " + strconv.Quote(k) +
							": a table name cannot contain a dot; select the schema with the Accept-Profile header"}
					}
					recInfo.ViaTable = k
					recInfo.ViaFromCol = cols[0]
					recInfo.ViaToCol = cols[1]
				}
				continue
			}
			// "!up" hint reverses the walk toward ancestors (single-table only). It is
			// only meaningful on 'recurse'; reject it elsewhere so a typo like
			// "start!up.5" fails loudly instead of silently parsing as "start.5".
			recurseUp := false
			if strings.HasSuffix(prefix, "!up") {
				prefix = strings.TrimSuffix(prefix, "!up")
				recurseUp = true
				if prefix != "recurse" {
					return nil, &ParseError{msg: "'!up' is only valid on 'recurse'"}
				}
			}
			switch prefix {
			case "start", "after":
				if recInfo == nil {
					recInfo = &RecursiveInfo{MaxDepth: -1}
				}
				if recInfo.StartField != "" {
					return nil, &ParseError{msg: "only one 'start'/'after' operator is allowed"}
				}
				recInfo.StartField = k
				recInfo.StartValue = rest
				recInfo.ExcludeStart = (prefix == "after")
			case "recurse":
				if recInfo == nil {
					recInfo = &RecursiveInfo{MaxDepth: -1}
				}
				if recInfo.RecurseField != "" {
					return nil, &ParseError{msg: "only one 'recurse' operator is allowed"}
				}
				recInfo.RecurseField = k
				recInfo.RecurseUp = recurseUp
				if rest == "all" {
					recInfo.MaxDepth = -1
				} else {
					depth, err := strconv.Atoi(rest)
					if err != nil || depth < 1 {
						return nil, &ParseError{msg: "recurse depth must be a positive integer or 'all'"}
					}
					recInfo.MaxDepth = depth
				}
			}
		}
	}
	if recInfo != nil {
		if recInfo.StartField == "" {
			return nil, &ParseError{msg: "'recurse' requires a 'start' or 'after' operator"}
		}
		if recInfo.RecurseField == "" {
			return nil, &ParseError{msg: "'start' requires a 'recurse' operator"}
		}
		if recInfo.ViaTable != "" && recInfo.StartField != recInfo.RecurseField {
			return nil, &ParseError{msg: "'via' requires 'start' and 'recurse' to use the same field"}
		}
		if recInfo.ViaTable != "" && recInfo.RecurseUp {
			return nil, &ParseError{msg: "'recurse!up' is single-table only; reverse a 'via' walk by swapping its columns"}
		}
		// Remove start/recurse/via from filters so they don't become WHERE clauses
		delete(filters, recInfo.StartField)
		if recInfo.StartField != recInfo.RecurseField {
			delete(filters, recInfo.RecurseField)
		}
		if recInfo.ViaTable != "" {
			delete(filters, recInfo.ViaTable)
			// Extract via.* edge table filters and parse them through the
			// standard PostgREST parser, supporting or/and/not/in/all operators.
			viaPrefix := recInfo.ViaTable + "."
			viaFilters := make(Filters)
			for k := range filters {
				if strings.HasPrefix(k, viaPrefix) {
					col := k[len(viaPrefix):]
					viaFilters[col] = filters[k]
					delete(filters, k)
				}
			}
			if len(viaFilters) > 0 {
				recInfo.ViaConditions = &WhereConditionNode{}
				viaKeys := []string{}
				for k := range viaFilters {
					viaKeys = append(viaKeys, k)
				}
				sort.Strings(viaKeys)
				for _, k := range viaKeys {
					for _, v := range viaFilters[k] {
						err = p.parseWhereCondition(recInfo.ViaTable, k, v, recInfo.ViaConditions)
						if err != nil {
							return nil, err
						}
					}
				}
			}
		}
		// Extract walk.* filters: these prune the traversal (injected inside the
		// CTE arms), mirroring the via.* extraction above but parsed against the
		// main table. Plain (non-walk.) filters fall through to the WHERE loop and
		// become result filters applied to the outer query.
		walkPrefix := "walk."
		walkFilters := make(Filters)
		for k := range filters {
			if strings.HasPrefix(k, walkPrefix) {
				walkFilters[k[len(walkPrefix):]] = filters[k]
				delete(filters, k)
			}
		}
		if len(walkFilters) > 0 {
			recInfo.WalkConditions = &WhereConditionNode{}
			walkKeys := make([]string, 0, len(walkFilters))
			for k := range walkFilters {
				walkKeys = append(walkKeys, k)
			}
			sort.Strings(walkKeys)
			for _, k := range walkKeys {
				for _, v := range walkFilters[k] {
					if err = p.parseWhereCondition(mainTable, k, v, recInfo.WalkConditions); err != nil {
						return nil, err
					}
				}
			}
		}
		parts.recursive = recInfo
	}

	// WHERE
	keys := []string{}
	for k := range filters {
		keys = append(keys, k)
	}
	sort.Strings(keys) // canonical order -> sorted alphabetically
	parts.whereConditionsTree = &WhereConditionNode{}
	for _, k := range keys {
		for _, v := range filters[k] {
			err = p.parseWhereCondition(mainTable, k, v, parts.whereConditionsTree)
			if err != nil {
				return nil, err
			}
		}
	}
	parts.nodeCount = p.nodes
	if err := checkAggregatesEnabled(parts.selectFields); err != nil {
		return nil, err
	}
	return parts, nil
}

var rangeRe = regexp.MustCompile(`^(\d+)?-(\d+)?$`)

// acceptedMediaTypes lists the media types of the Accept headers without
// their parameters, separated by ", ", as PostgREST's MediaTypeError
// (PGRST107) names them. A plan keeps its format, for and options (see
// PlanRequest.mediaType), as PostgREST's toMime.
func acceptedMediaTypes(headers []string) string {
	var types []string
	for _, h := range headers {
		for _, t := range strings.Split(h, ",") {
			if mt, params, err := mime.ParseMediaType(t); err == nil && isPlanMediaType(mt) {
				types = append(types, parsePlan(mt, params).mediaType())
				continue
			}
			t, _, _ = strings.Cut(t, ";")
			if t = strings.TrimSpace(t); t != "" {
				types = append(types, t)
			}
		}
	}
	return strings.Join(types, ", ")
}

func (p PostgRestParser) getQueryOptions(req *Request) QueryOptions {
	header := req.Header
	options := QueryOptions{}

	acceptHeaders := header.Values("Accept")
	mediatype, plan := contentNegotiation(acceptHeaders)
	options.accept = acceptHeaders
	if plan != nil {
		// the statement explained is the one of the plan's for
		options.Plan = plan
		mediatype = planOutputType(plan)
	}

	switch mediatype {
	case "application/vnd.pgrst.object+json":
		options.ContentType = mediatype
		options.Singular = true
	case "application/json",
		"text/csv",
		"application/octet-stream":
		options.ContentType = mediatype
	default:
		options.ContentType = "unknown/unknown"
	}

	preferValues := header.Values("Prefer")
	for _, prefer := range preferValues {
		parts := strings.Split(prefer, ",")
		for _, part := range parts {
			preferValue := strings.TrimSpace(part)

			// The first value of a preference wins, as in PostgREST
			// (Preferences.hs, fromHeaders).
			switch preferValue {
			case "return=representation", "return=minimal", "return=headers-only":
				if options.Return == "" {
					options.Return = preferValue[len("return="):]
					options.ReturnRepresentation = options.Return == "representation"
				}
			case "resolution=merge-duplicates":
				if !options.IgnoreDuplicates {
					options.MergeDuplicates = true
				}
			case "resolution=ignore-duplicates":
				if !options.MergeDuplicates {
					options.IgnoreDuplicates = true
				}
			case "params=single-object":
				options.ParamsAsSingleObject = true
			case "tx=commit":
				if !options.TxRollback {
					options.TxCommit = true
				}
			case "tx=rollback":
				if !options.TxCommit {
					options.TxRollback = true
				}
			case "count=exact", "count=planned", "count=estimated":
				// Only count=exact counts here. A table write also counts
				// with count=estimated (see countEstimated); count=planned
				// leaves the total unknown (card 32483).
				if options.CountPreference == "" {
					options.CountPreference = preferValue[len("count="):]
					if preferValue == "count=exact" {
						options.Count = "exact"
					}
				}
			case "read-marker":
				// smoothdb's own: honoured by a read of a table or a view
				// (see Select)
				options.ReadMarker = true
			}
		}
	}

	options.RangeMin = -1
	options.RangeMax = -1
	rangeValues := header.Values("Range")
	if l := len(rangeValues); l != 0 {
		r := rangeValues[l-1]
		matches := rangeRe.FindStringSubmatch(r)
		if matches != nil {
			var err error
			options.HasRange = true
			options.RangeMin, err = strconv.ParseInt(matches[1], 10, 64)
			if err != nil {
				options.RangeMin = -1
			}
			options.RangeMax, err = strconv.ParseInt(matches[2], 10, 64)
			if err != nil {
				options.RangeMax = -1
			}
		}
	}

	// jq= and jq_args= query parameters (jq-update, response transform).
	// The parser removes them from the filters (see parse), the executors
	// pick them up from here.
	if strings.Contains(req.URL.RawQuery, "jq") {
		query := req.URL.Query()
		options.JQ = query.Get("jq")
		options.JQArgs = query.Get("jq_args")
	}

	var schemaProfile string
	switch req.Method {
	case "GET", "HEAD":
		schemaProfile = "Accept-Profile"
	case "POST", "PUT", "PATCH", "DELETE":
		schemaProfile = "Content-Profile"
	}
	if ap := header.Get(schemaProfile); ap != "" {
		options.Schema = ap
		options.SchemaNegotiated = true
	}
	if options.Schema == "" {
		options.Schema = getDefaultSchema()
		options.SchemaNegotiated = len(exposedSchemas()) > 1
	}
	return options
}
