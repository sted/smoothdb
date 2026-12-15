package database

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/samber/lo"
)

type RelType int

const (
	O2M RelType = iota
	M2O
	O2O
	M2M
	Computed
)

type Relationship struct {
	Type            RelType
	Table           string
	Columns         []string
	RelatedTable    string
	RelatedColumns  []string
	JunctionTable   string
	JColumns        []string
	JRelatedColumns []string
	ForeignKey      string
	// The two constraints of an M2M junction, as PostgREST's Junction names
	// them: JForeignKey goes from the junction to Table, JRelatedForeignKey
	// from the junction to RelatedTable. The error bodies use them.
	JForeignKey        string
	JRelatedForeignKey string
	// Computed relationship fields
	FunctionName   string // function name (e.g., "read_principals")
	FunctionSchema string // function schema (e.g., "public")
	ReturnIsSet    bool   // whether the function returns SETOF
}

type SchemaInfo struct {
	// ServerVersion is the PostgreSQL version as server_version_num (160015 is
	// 16.15), read with the rest of the cache and so refreshed on every schema
	// reload. Gate a feature on it with ServerAtLeast, see its convention.
	ServerVersion           int
	cachedTypes             map[uint32]Type
	cachedComposites        []Type
	cachedTables            map[string]Table
	cachedColumnTypes       map[string]map[string]ColumnType
	cachedPrimaryKeys       map[string]Constraint
	cachedForeignKeys       map[string][]ForeignKey
	cachedUniqueConstraints map[string][]Constraint
	cachedCheckConstraints  map[string][]Constraint
	cachedRelationships     map[string][]Relationship
	cachedFunctions         map[string][]Function // the overloads of each name, see FindFunction
	functions               functionIndex         // every function by name, see noRpc
	tableHints              map[string]*fuzzySet  // the tables and views of each schema, for the PGRST205 hint
	functionHints           map[string]*fuzzySet  // the callable functions of each schema, for the PGRST202 hint
	// the primary key columns of a view, inferred from its base tables
	// (see addViewPrimaryKeys)
	cachedViewPrimaryKeys map[string][]string
	// the views and materialized views, by schema-qualified name
	cachedViews map[string]bool
	// callColumnTypes are the types of the output columns of a function
	// call, by the names the call builder reads them with (see withCallColumns).
	// Only the copy of a call sets it.
	callColumnTypes map[string]map[string]ColumnType
}

func NewSchemaInfo(ctx context.Context, db *Database) (*SchemaInfo, error) {
	dbi := &SchemaInfo{}
	dbi.cachedTypes = map[uint32]Type{}
	dbi.cachedTables = map[string]Table{}
	dbi.cachedColumnTypes = map[string]map[string]ColumnType{}
	dbi.cachedPrimaryKeys = map[string]Constraint{}
	dbi.cachedForeignKeys = map[string][]ForeignKey{}
	dbi.cachedUniqueConstraints = map[string][]Constraint{}
	dbi.cachedCheckConstraints = map[string][]Constraint{}
	dbi.cachedRelationships = map[string][]Relationship{}
	dbi.cachedFunctions = map[string][]Function{}

	// Server version, first: an introspection query below may branch on it
	version, err := GetServerVersion(ctx)
	if err != nil {
		return nil, err
	}
	dbi.ServerVersion = version
	// Types
	types, err := GetTypes(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range types {
		dbi.cachedTypes[t.Id] = t
		if t.IsComposite {
			dbi.cachedComposites = append(dbi.cachedComposites, t)
		}
	}
	// Tables
	tables, err := GetTables(ctx)
	if err != nil {
		return nil, err
	}
	// The cached tables carry no columns: nothing reads them from the cache
	// (the column types are cached below, the admin API reads the columns
	// live), and reading them here cost a query per relation (card 32946
	// column-lookups).
	for _, t := range tables {
		dbi.cachedTables[_s(t.Name, t.Schema)] = t
	}
	// Views (added to cachedTables so they can participate in embedding)
	views, err := GetViews(ctx)
	if err != nil {
		return nil, err
	}
	dbi.cachedViews = map[string]bool{}
	for _, v := range views {
		fview := _s(v.Name, v.Schema)
		dbi.cachedViews[fview] = true
		if _, exists := dbi.cachedTables[fview]; !exists {
			dbi.cachedTables[fview] = Table{
				Name:   v.Name,
				Schema: v.Schema,
				Owner:  v.Owner,
			}
		}
	}
	dbi.tableHints = hintSets(indexTables(dbi.cachedTables), maxTablesForFuzzySearch)
	// Column types
	colTypes, err := GetColumnTypes(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range colTypes {
		ftable := _s(t.Table, t.Schema)
		if _, ok := dbi.cachedColumnTypes[ftable]; !ok {
			dbi.cachedColumnTypes[ftable] = map[string]ColumnType{}
		}
		dbi.cachedColumnTypes[ftable][t.Name] = t
	}
	// Constraints
	constraints, err := GetConstraints(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, c := range constraints {
		ftable := _s(c.Table, c.Schema)
		switch c.Type {
		case "primary":
			dbi.cachedPrimaryKeys[ftable] = c
		case "foreign":
			freltable := _s(*c.RelatedTable, *c.RelatedSchema)
			// Here we skip foreign keys from or to partitions
			if !dbi.cachedTables[ftable].IsPartition && !dbi.cachedTables[freltable].IsPartition {
				dbi.cachedForeignKeys[ftable] = append(dbi.cachedForeignKeys[ftable], *constraintToForeignKey(&c))
			}
		case "unique":
			dbi.cachedUniqueConstraints[ftable] = append(dbi.cachedUniqueConstraints[ftable], c)
		case "check":
			dbi.cachedCheckConstraints[ftable] = append(dbi.cachedCheckConstraints[ftable], c)
		}
	}
	// The tables in sorted order: the relationships of a table come out in
	// the same order on every load (an embed by column takes the first match).
	var pk *Constraint
	for _, t := range slices.Sorted(maps.Keys(dbi.cachedForeignKeys)) {
		fkeys := dbi.cachedForeignKeys[t]
		c, ok := dbi.cachedPrimaryKeys[t]
		if ok {
			pk = &c
		} else {
			pk = nil
		}
		for _, fk := range fkeys {
			dbi.addRelationships(&fk, pk)
		}

		// check junction tables: for now when they have exactly two foreign keys @@
		if len(fkeys) == 2 && pk != nil && lo.Every(pk.Columns, fkeys[0].Columns) && lo.Every(pk.Columns, fkeys[1].Columns) {
			dbi.addM2MRelationships(fkeys)
		}
	}
	// View relationships
	viewColDeps, err := GetViewColDeps(ctx)
	if err != nil {
		return nil, err
	}
	dbi.addViewRelationships(viewColDeps)
	dbi.addViewPrimaryKeys(viewColDeps)

	// Functions
	functions, err := GetFunctions(ctx)
	if err != nil {
		return nil, err
	}
	dbi.cachedFunctions = cacheFunctions(functions)
	dbi.functions = indexFunctions(functions)
	dbi.functionHints = hintSets(dbi.functions.callable, 0)
	// Computed relationships: detect functions with a single IN argument of table type
	for _, f := range functions {
		// Count IN arguments (mode 0 means default=IN, 'i' means explicit IN)
		var inArgs []Argument
		for _, arg := range f.Arguments {
			if arg.Mode == 0 || arg.Mode == 'i' {
				inArgs = append(inArgs, arg)
			}
		}
		if len(inArgs) != 1 {
			continue
		}
		// The IN argument's type must be a table type
		argType, ok := dbi.cachedTypes[inArgs[0].TypeId]
		if !ok || !argType.IsTable {
			continue
		}
		// The return type must be a table or composite type
		retType, ok := dbi.cachedTypes[f.ReturnTypeId]
		if !ok || (!retType.IsTable && !retType.IsComposite) {
			continue
		}
		sourceTable := _s(argType.Name, argType.Schema)
		relatedTable := _s(retType.Name, retType.Schema)
		// ROWS 1 hint means the function effectively returns a single row (to-one)
		returnIsSet := f.ReturnIsSet && f.ReturnRows != 1
		rel := Relationship{
			Type:           Computed,
			Table:          sourceTable,
			RelatedTable:   relatedTable,
			FunctionName:   f.Name,
			FunctionSchema: f.Schema,
			ReturnIsSet:    returnIsSet,
		}
		dbi.cachedRelationships[sourceTable] = append(dbi.cachedRelationships[sourceTable], rel)
	}
	dbi.removeInternal(exposedSchemas())
	return dbi, nil
}

// exposedSchemas is Database.ExposedSchemas; empty (every schema exposed)
// without an engine.
func exposedSchemas() []string {
	if dbe == nil {
		return nil
	}
	return dbe.config.ExposedSchemas
}

// isExposed reports whether schema is in exposed; every schema is when
// exposed is empty.
func isExposed(schema string, exposed []string) bool {
	return len(exposed) == 0 || slices.Contains(exposed, schema)
}

// removeInternal drops the relationships to a relation outside the exposed
// schemas, or through a junction outside them, as PostgREST's removeInternal
// (SchemaCache.hs). An embed then never resolves to a relation that the API
// does not expose. It does nothing when ExposedSchemas is empty.
func (si *SchemaInfo) removeInternal(exposed []string) {
	if len(exposed) == 0 {
		return
	}
	for table, rels := range si.cachedRelationships {
		si.cachedRelationships[table] = slices.DeleteFunc(rels, func(rel Relationship) bool {
			relatedSchema, _ := splitTableName(rel.RelatedTable)
			if !isExposed(relatedSchema, exposed) {
				return true
			}
			if rel.Type == M2M {
				junctionSchema, _ := splitTableName(rel.JunctionTable)
				return !isExposed(junctionSchema, exposed)
			}
			return false
		})
	}
}

func (si *SchemaInfo) GetTypeById(id uint32) *Type {
	if si == nil {
		return nil
	}
	t, ok := si.cachedTypes[id]
	if !ok {
		return nil
	}
	return &t
}

func (si *SchemaInfo) GetTable(ftable string) *Table {
	t, ok := si.cachedTables[ftable]
	if !ok {
		return nil
	}
	return &t
}

func (si *SchemaInfo) GetColumnType(ftable string, column string) *ColumnType {
	if ct, ok := si.callColumnTypes[ftable][column]; ok {
		return &ct
	}
	t, ok := si.cachedColumnTypes[ftable]
	if !ok {
		return nil
	}
	ct, ok := t[column]
	if !ok {
		return nil
	}
	return &ct
}

// withColumnTypesOf returns si when it knows the columns of schema.table, and
// otherwise a copy that also holds them, read from the database now: a Go
// caller inserting into a table it has just created needs the column types
// (see insertRows) before the next schema reload. The cache is left as it is;
// a relation that does not exist is left to PostgreSQL (42P01).
func (si *SchemaInfo) withColumnTypesOf(ctx context.Context, table, schema string) (*SchemaInfo, error) {
	ftable := _s(table, schema)
	if si != nil {
		if _, ok := si.cachedColumnTypes[ftable]; ok {
			return si, nil
		}
	}
	types, err := columnTypesOf(ctx, _sq(table, schema))
	if err != nil || len(types) == 0 {
		return si, err
	}
	var clone SchemaInfo
	if si != nil {
		clone = *si
	}
	clone.cachedColumnTypes = make(map[string]map[string]ColumnType, len(clone.cachedColumnTypes)+1)
	if si != nil {
		maps.Copy(clone.cachedColumnTypes, si.cachedColumnTypes)
	}
	columns := make(map[string]ColumnType, len(types))
	for _, t := range types {
		columns[t.Name] = t
	}
	clone.cachedColumnTypes[ftable] = columns
	return &clone, nil
}

func (si *SchemaInfo) GetPrimaryKey(ftable string) *Constraint {
	c, ok := si.cachedPrimaryKeys[ftable]
	if !ok {
		return nil
	}
	return &c
}

// addViewPrimaryKeys infers the primary key of each view, as PostgREST does
// (SchemaCache.hs, addViewPrimaryKeys): a base table whose primary key
// columns all appear in the view gives them, each as the first view column
// that comes from it. The columns are in the order of the view (deps comes
// ordered by view and column).
func (si *SchemaInfo) addViewPrimaryKeys(deps []ViewColDep) {
	si.cachedViewPrimaryKeys = map[string][]string{}
	for start := 0; start < len(deps); {
		end := start
		for end < len(deps) && deps[end].ViewSchema == deps[start].ViewSchema && deps[end].ViewName == deps[start].ViewName {
			end++
		}
		view := deps[start:end]
		// the first view column of each base column
		first := map[[2]string]int{}
		for i, d := range view {
			key := [2]string{_s(d.BaseTable, d.BaseSchema), d.BaseColumn}
			if _, ok := first[key]; !ok {
				first[key] = i
			}
		}
		var cols []int
		seen := map[string]bool{}
		for _, d := range view {
			ftable := _s(d.BaseTable, d.BaseSchema)
			pk, ok := si.cachedPrimaryKeys[ftable]
			if !ok || seen[ftable] {
				continue
			}
			seen[ftable] = true
			var found []int
			for _, c := range pk.Columns {
				if i, ok := first[[2]string{ftable, c}]; ok {
					found = append(found, i)
				}
			}
			if len(found) == len(pk.Columns) {
				cols = append(cols, found...)
			}
		}
		if len(cols) > 0 {
			slices.Sort(cols)
			names := make([]string, len(cols))
			for i, c := range cols {
				names[i] = view[c].ViewColumn
			}
			si.cachedViewPrimaryKeys[_s(view[0].ViewName, view[0].ViewSchema)] = names
		}
		start = end
	}
}

// hasRelation says whether the cache knows the table or view ftable.
func (si *SchemaInfo) hasRelation(ftable string) bool {
	if _, ok := si.cachedTables[ftable]; ok {
		return true
	}
	_, ok := si.cachedColumnTypes[ftable]
	return ok
}

// GetKeyColumns returns the primary key columns of a table, or the inferred
// ones of a view (see addViewPrimaryKeys), nil when there are none.
func (si *SchemaInfo) GetKeyColumns(ftable string) []string {
	if c, ok := si.cachedPrimaryKeys[ftable]; ok {
		return c.Columns
	}
	return si.cachedViewPrimaryKeys[ftable]
}

func (si *SchemaInfo) GetForeignKeys(ftable string) []ForeignKey {
	return si.cachedForeignKeys[ftable]
}

func (si *SchemaInfo) GetRelationships(ftable string) []Relationship {
	return si.cachedRelationships[ftable]
}

func (si *SchemaInfo) FindRelationshipByCol(ftable, col string) *Relationship {
	rels := si.GetRelationships(ftable)
	for _, rel := range rels {
		if len(rel.Columns) == 1 && rel.Columns[0] == col {
			return &rel
		}
	}
	for _, rel := range rels {
		if len(rel.RelatedColumns) == 1 && rel.RelatedColumns[0] == col {
			return &rel
		}
	}
	return nil
}

// FindRelationshipsByHintCol returns the relationships of ftable to
// relatedTable that a column hint selects, relatedTable!col(...), as PostgREST
// matches them (Plan.hs findRel): a one-to-many, many-to-one or one-to-one
// relationship whose single foreign key column, on either side, is col. In a
// self-relationship only the one-to-many side matches, by the referencing
// column (/organizations?select=auditees:organizations!auditor(*)).
// Relationships to other relations than relatedTable never match, even when
// they carry the same column (card 34668 column-hint-embed).
func (si *SchemaInfo) FindRelationshipsByHintCol(ftable, relatedTable, col string) []Relationship {
	var found []Relationship
	for _, rel := range si.GetRelationships(ftable) {
		if rel.RelatedTable != relatedTable || (rel.Type != M2O && rel.Type != O2M && rel.Type != O2O) {
			continue
		}
		local := len(rel.Columns) == 1 && rel.Columns[0] == col
		ref := len(rel.RelatedColumns) == 1 && rel.RelatedColumns[0] == col
		if rel.Table == rel.RelatedTable {
			if rel.Type == O2M && ref {
				found = append(found, rel)
			}
		} else if local || ref {
			found = append(found, rel)
		}
	}
	return found
}

// FindRelationshipsByTarget returns the relationships of ftable that an
// embed without a hint selects when its name, target, is not a relation, as
// PostgREST does (Plan.hs findRel). A foreign key of ftable to itself matches
// by its single column, on the many-to-one side only (the parent):
// /family_tree?select=parent(*). Another foreign key matches by its
// constraint or by its single column on the side of ftable, and only when
// the related relation is a table: /projects?select=client_id(*). A
// many-to-many never matches.
func (si *SchemaInfo) FindRelationshipsByTarget(ftable, target string) []Relationship {
	var found []Relationship
	for _, rel := range si.GetRelationships(ftable) {
		if rel.Type != M2O && rel.Type != O2M && rel.Type != O2O {
			continue
		}
		single := len(rel.Columns) == 1 && rel.Columns[0] == target
		if rel.Table == rel.RelatedTable {
			if rel.Type == M2O && single {
				found = append(found, rel)
			}
		} else if !si.cachedViews[rel.RelatedTable] && (rel.ForeignKey == target || single) {
			found = append(found, rel)
		}
	}
	return found
}

func (si *SchemaInfo) FindRelationshipByFK(ftable, fk string) *Relationship {
	rels := si.GetRelationships(ftable)
	for _, rel := range rels {
		if rel.ForeignKey == fk {
			return &rel
		}
	}
	return nil
}

func (si *SchemaInfo) addRelationships(fk *ForeignKey, pk *Constraint) {
	ftable := _s(fk.Table, fk.Schema)
	freltable := _s(fk.RelatedTable, fk.RelatedSchema)

	var uniqueSource bool
	if pk != nil {
		if arrayEqualUnordered(fk.Columns, pk.Columns) {
			uniqueSource = true
		}
	}
	uc := si.cachedUniqueConstraints[ftable]
	for _, u := range uc {
		if arrayEqualUnordered(fk.Columns, u.Columns) {
			uniqueSource = true
			break
		}
	}
	var type1, type2 RelType
	if uniqueSource {
		type1, type2 = O2O, O2O
	} else {
		type1, type2 = M2O, O2M
	}
	rels := [2]Relationship{
		{
			Type:           type1,
			Table:          ftable,
			Columns:        fk.Columns,
			RelatedTable:   freltable,
			RelatedColumns: fk.RelatedColumns,
			ForeignKey:     fk.Name,
		},
		{
			Type:           type2,
			Table:          freltable,
			Columns:        fk.RelatedColumns,
			RelatedTable:   ftable,
			RelatedColumns: fk.Columns,
			ForeignKey:     fk.Name,
		},
	}
	si.cachedRelationships[ftable] = append(si.cachedRelationships[ftable], rels[0])
	si.cachedRelationships[freltable] = append(si.cachedRelationships[freltable], rels[1])
}

func (si *SchemaInfo) addM2MRelationships(fkeys []ForeignKey) {
	ftable := _s(fkeys[0].RelatedTable, fkeys[0].RelatedSchema)
	freltable := _s(fkeys[1].RelatedTable, fkeys[1].RelatedSchema)
	fjtable := _s(fkeys[0].Table, fkeys[0].Schema)

	rels := [2]Relationship{
		{
			Type:               M2M,
			Table:              ftable,
			Columns:            fkeys[0].RelatedColumns,
			RelatedTable:       freltable,
			RelatedColumns:     fkeys[1].RelatedColumns,
			JunctionTable:      fjtable,
			JColumns:           fkeys[0].Columns,
			JRelatedColumns:    fkeys[1].Columns,
			ForeignKey:         fkeys[0].Name,
			JForeignKey:        fkeys[0].Name,
			JRelatedForeignKey: fkeys[1].Name,
		},
		{
			Type:               M2M,
			Table:              freltable,
			Columns:            fkeys[1].RelatedColumns,
			RelatedTable:       ftable,
			RelatedColumns:     fkeys[0].RelatedColumns,
			JunctionTable:      fjtable,
			JColumns:           fkeys[1].Columns,
			JRelatedColumns:    fkeys[0].Columns,
			ForeignKey:         fkeys[1].Name,
			JForeignKey:        fkeys[1].Name,
			JRelatedForeignKey: fkeys[0].Name,
		},
	}

	si.cachedRelationships[ftable] = append(si.cachedRelationships[ftable], rels[0])
	si.cachedRelationships[freltable] = append(si.cachedRelationships[freltable], rels[1])
}

// addViewRelationships detects FK-based relationships for views.
// For each FK (T1.cols → T2.refcols), a "surface" is any table or view that exposes
// those columns. This creates relationships between all surface pairs,
// skipping table↔table pairs (already handled by addRelationships).
func (si *SchemaInfo) addViewRelationships(deps []ViewColDep) {
	type baseCol struct{ table, col string }

	// surfaceMap: (baseTable, baseColumn) → list of surfaces exposing that column
	type surface struct {
		name, schema, colName string
		isView                bool
	}
	surfaceMap := map[baseCol][]surface{}

	// Add views as surfaces
	for _, d := range deps {
		key := baseCol{_s(d.BaseTable, d.BaseSchema), d.BaseColumn}
		surfaceMap[key] = append(surfaceMap[key], surface{d.ViewName, d.ViewSchema, d.ViewColumn, true})
	}
	// The maps are read in sorted key order, so that the surfaces, and the
	// relationships built from them, come out in the same order on every
	// load.
	fkTables := slices.Sorted(maps.Keys(si.cachedForeignKeys))
	// Add base tables themselves as surfaces
	for _, t := range fkTables {
		for _, fk := range si.cachedForeignKeys[t] {
			for _, col := range fk.Columns {
				key := baseCol{_s(fk.Table, fk.Schema), col}
				surfaceMap[key] = append(surfaceMap[key], surface{fk.Table, fk.Schema, col, false})
			}
			for _, col := range fk.RelatedColumns {
				key := baseCol{_s(fk.RelatedTable, fk.RelatedSchema), col}
				surfaceMap[key] = append(surfaceMap[key], surface{fk.RelatedTable, fk.RelatedSchema, col, false})
			}
		}
	}
	// Add M2M endpoint columns as table surfaces
	for _, k := range slices.Sorted(maps.Keys(si.cachedRelationships)) {
		for _, rel := range si.cachedRelationships[k] {
			if rel.Type != M2M {
				continue
			}
			tSchema, tName := splitTableName(rel.Table)
			for _, col := range rel.Columns {
				key := baseCol{rel.Table, col}
				surfaceMap[key] = append(surfaceMap[key], surface{tName, tSchema, col, false})
			}
			// Also add junction table columns
			jSchema, jTable := splitTableName(rel.JunctionTable)
			for _, col := range rel.JColumns {
				key := baseCol{rel.JunctionTable, col}
				surfaceMap[key] = append(surfaceMap[key], surface{jTable, jSchema, col, false})
			}
			for _, col := range rel.JRelatedColumns {
				key := baseCol{rel.JunctionTable, col}
				surfaceMap[key] = append(surfaceMap[key], surface{jTable, jSchema, col, false})
			}
		}
	}
	// Deduplicate table surfaces
	for key, surfaces := range surfaceMap {
		seen := map[string]bool{}
		deduped := surfaces[:0]
		for _, s := range surfaces {
			id := _s(s.name, s.schema) + "." + s.colName
			if !seen[id] {
				seen[id] = true
				deduped = append(deduped, s)
			}
		}
		surfaceMap[key] = deduped
	}

	// collectSurfaces returns surfaces that expose ALL given columns of a base table
	type surfaceEntry struct {
		name, schema string
		cols         []string
		isView       bool
	}
	// sortSurfaces puts the surfaces in an exposed schema first, then the
	// views, then orders by schema and name. A surface in a hidden schema
	// loses to any exposed one: removeInternal drops it later, so it must not
	// win a deduplication. Among exposed surfaces a view comes before a base
	// table. With ExposedSchemas empty every schema is exposed.
	exposed := exposedSchemas()
	sortSurfaces := func(s []surfaceEntry) {
		slices.SortStableFunc(s, func(a, b surfaceEntry) int {
			return cmp.Or(
				-compareBool(isExposed(a.schema, exposed), isExposed(b.schema, exposed)),
				-compareBool(a.isView, b.isView),
				cmp.Compare(a.schema, b.schema),
				cmp.Compare(a.name, b.name),
			)
		})
	}
	// A view can select a base column more than once. It then gives one
	// entry for each combination of its columns, as PostgREST's
	// expandKeyDepCols: the view gets one relationship per combination. The
	// cols of an entry are in the order of the base columns.
	collectSurfaces := func(table, schema string, cols []string) []surfaceEntry {
		fbase := _s(table, schema)
		type skey struct{ name, schema string }
		type candidate struct {
			isView bool
			cols   [][]string // the surface columns of each base column
		}
		candidates := map[skey]*candidate{}
		for i, col := range cols {
			for _, s := range surfaceMap[baseCol{fbase, col}] {
				sk := skey{s.name, s.schema}
				if _, ok := candidates[sk]; !ok {
					candidates[sk] = &candidate{isView: s.isView, cols: make([][]string, len(cols))}
				}
				candidates[sk].cols[i] = append(candidates[sk].cols[i], s.colName)
			}
		}
		var result []surfaceEntry
		for sk, c := range candidates {
			combos := [][]string{nil}
			for _, choices := range c.cols {
				var next [][]string
				for _, combo := range combos {
					for _, choice := range choices {
						next = append(next, append(slices.Clone(combo), choice))
					}
				}
				combos = next
			}
			// a base column the surface lacks leaves no combination
			for _, combo := range combos {
				result = append(result, surfaceEntry{name: sk.name, schema: sk.schema, cols: combo, isView: c.isView})
			}
		}
		sortSurfaces(result)
		return result
	}

	// For each FK, create relationships between all surface pairs (skipping table↔table)
	for _, t := range fkTables {
		for _, fk := range si.cachedForeignKeys[t] {
			fbaseTable := _s(fk.Table, fk.Schema)
			var uniqueSource bool
			if pk, ok := si.cachedPrimaryKeys[fbaseTable]; ok {
				if arrayEqualUnordered(fk.Columns, pk.Columns) {
					uniqueSource = true
				}
			}
			for _, uc := range si.cachedUniqueConstraints[fbaseTable] {
				if arrayEqualUnordered(fk.Columns, uc.Columns) {
					uniqueSource = true
					break
				}
			}

			srcSurfaces := collectSurfaces(fk.Table, fk.Schema, fk.Columns)
			tgtSurfaces := collectSurfaces(fk.RelatedTable, fk.RelatedSchema, fk.RelatedColumns)

			for _, src := range srcSurfaces {
				for _, tgt := range tgtSurfaces {
					if !src.isView && !tgt.isView {
						continue // table↔table already handled
					}
					fsrc := _s(src.name, src.schema)
					ftgt := _s(tgt.name, tgt.schema)
					var type1, type2 RelType
					if uniqueSource {
						type1, type2 = O2O, O2O
					} else {
						type1, type2 = M2O, O2M
					}
					si.cachedRelationships[fsrc] = append(si.cachedRelationships[fsrc], Relationship{
						Type: type1, Table: fsrc, Columns: src.cols,
						RelatedTable: ftgt, RelatedColumns: tgt.cols, ForeignKey: fk.Name,
					})
					si.cachedRelationships[ftgt] = append(si.cachedRelationships[ftgt], Relationship{
						Type: type2, Table: ftgt, Columns: tgt.cols,
						RelatedTable: fsrc, RelatedColumns: src.cols, ForeignKey: fk.Name,
					})
				}
			}
		}
	}

	// M2M view relationships: for each existing M2M between base tables,
	// create M2M rels for view surfaces on both sides and the junction.
	// Only process each M2M pair once (deduplicate by junction + sorted table pair).
	// Iterate the relationships map in sorted key order so the deduplication
	// below (first junction wins) is deterministic across runs, and prefers
	// view junctions so callers only need privileges on the exposed schema.
	seen := map[string]bool{}
	relKeys := make([]string, 0, len(si.cachedRelationships))
	for k := range si.cachedRelationships {
		relKeys = append(relKeys, k)
	}
	sort.Strings(relKeys)
	for _, k := range relKeys {
		rels := si.cachedRelationships[k]
		for _, rel := range rels {
			if rel.Type != M2M {
				continue
			}
			// Deduplicate: use sorted table pair + junction to identify unique M2M
			pairKey := rel.Table + "|" + rel.RelatedTable + "|" + rel.JunctionTable
			if rel.Table > rel.RelatedTable {
				pairKey = rel.RelatedTable + "|" + rel.Table + "|" + rel.JunctionTable
			}
			if seen[pairKey] {
				continue
			}
			seen[pairKey] = true

			jSchema, jTable := splitTableName(rel.JunctionTable)
			tSchema, tName := splitTableName(rel.Table)
			rSchema, rName := splitTableName(rel.RelatedTable)

			tableSurfaces := collectSurfaces(tName, tSchema, rel.Columns)
			relSurfaces := collectSurfaces(rName, rSchema, rel.RelatedColumns)
			// collectSurfaces puts the view junctions first, so the
			// synthesized M2M between two view endpoints goes through a
			// junction in the same (or similarly accessible) schema, not
			// through a hidden base schema the caller may have no USAGE on.
			juncSurfaces := collectSurfaces(jTable, jSchema, append(rel.JColumns, rel.JRelatedColumns...))

			for _, ts := range tableSurfaces {
				for _, rs := range relSurfaces {
					for _, js := range juncSurfaces {
						if !ts.isView && !rs.isView && !js.isView {
							continue
						}
						// a junction in a hidden schema never takes the
						// place of an exposed one (see removeInternal)
						if !isExposed(js.schema, exposed) {
							continue
						}
						fts := _s(ts.name, ts.schema)
						frs := _s(rs.name, rs.schema)
						fjs := _s(js.name, js.schema)
						// Skip if a M2M between these two endpoints already exists
						endpointKey := fts + "|" + frs
						if seen[endpointKey] {
							continue
						}
						seen[endpointKey] = true

						jCols := js.cols[:len(rel.JColumns)]
						jRelCols := js.cols[len(rel.JColumns):]

						si.cachedRelationships[fts] = append(si.cachedRelationships[fts], Relationship{
							Type: M2M, Table: fts, Columns: ts.cols,
							RelatedTable: frs, RelatedColumns: rs.cols,
							JunctionTable: fjs, JColumns: jCols, JRelatedColumns: jRelCols,
							ForeignKey:  rel.ForeignKey,
							JForeignKey: rel.JForeignKey, JRelatedForeignKey: rel.JRelatedForeignKey,
						})
						si.cachedRelationships[frs] = append(si.cachedRelationships[frs], Relationship{
							Type: M2M, Table: frs, Columns: rs.cols,
							RelatedTable: fts, RelatedColumns: ts.cols,
							JunctionTable: fjs, JColumns: jRelCols, JRelatedColumns: jCols,
							ForeignKey:  rel.ForeignKey,
							JForeignKey: rel.JRelatedForeignKey, JRelatedForeignKey: rel.JForeignKey,
						})
					}
				}
			}
		}
	}
}

// filterRelationships returns the relationships to relatedTable, and with a
// hint fk only those of the constraint fk. A foreign key of a relation to
// itself follows PostgREST (Plan.hs findRel, relIsSelf). Without a hint only
// its one-to-many side matches the name of the relation (the children); the
// parent is named by the column (see FindRelationshipsByTarget). With a hint
// it never matches the constraint: the hint can only name the referencing
// column of the children (see FindRelationshipsByHintCol). A many-to-many of
// a relation to itself still matches, also by the constraint of its
// junction. PostgREST has no such relationship, and CollHub reads the
// members of a group with it.
func filterRelationships(rels []Relationship, relatedTable, fk string) []Relationship {
	return lo.Filter(rels, func(rel Relationship, _ int) bool {
		// Computed relationships are matched by function name, not by RelatedTable
		if rel.Type == Computed {
			return false
		}
		if rel.Type != M2M && rel.Table == rel.RelatedTable && (fk != "" || rel.Type == M2O) {
			return false
		}
		return rel.RelatedTable == relatedTable && (fk == "" || rel.ForeignKey == fk)
	})
}

// cacheFunctions groups the functions by schema-qualified name, each name
// keeping all its overloads (PostgREST's RoutineMap), in compareOverloads
// order. A function with an unnamed argument is left out, unless that
// argument is its only input: a call can pass the body to it (see
// FindFunctionFor).
func cacheFunctions(functions []Function) map[string][]Function {
	cached := map[string][]Function{}
	for _, f := range functions {
		if f.HasUnnamed && f.singleUnnamed() == nil {
			continue
		}
		fname := _s(f.Name, f.Schema)
		cached[fname] = append(cached[fname], f)
	}
	for _, overloads := range cached {
		slices.SortFunc(overloads, func(f1, f2 Function) int { return compareOverloads(&f1, &f2) })
	}
	return cached
}

// AmbiguousFunctionError: more than one overload of a function accepts the
// argument names of a call (300, PostgREST PGRST203)
type AmbiguousFunctionError struct {
	msg  string
	Hint string
}

func (e AmbiguousFunctionError) Error() string { return e.msg }

// FindFunction returns the overload of the function name (schema.name, as _s
// builds it) that a call with the argument names keys invokes, chosen as
// PostgREST chooses it (Plan.hs findProc): by the names alone, an overload
// matching when each key names one of its input arguments and each input
// argument without a default has a key. The overload decides the shape of
// the response and whether a POST runs READ ONLY.
//
// With no match it returns nil, and the call is left to PostgreSQL: it fails
// there, or reaches a function the cache does not hold, one with an unnamed
// argument. With more than one it returns an AmbiguousFunctionError naming
// them, where PostgreSQL would pick one by its type rules or fail.
func (si *SchemaInfo) FindFunction(name string, keys []string) (*Function, error) {
	return si.FindFunctionFor(name, keys, "")
}

// FindFunctionFor is FindFunction for a POST whose body can fill a single
// unnamed parameter of type raw (see RawBody; "" for none), as PostgREST's
// findProc. A "json" body passes its keys, and falls back to an overload
// with one unnamed json or jsonb parameter when no overload takes the keys.
// A "text", "xml" or "bytea" body passes no key: it calls an overload
// with one unnamed parameter of that type, or one whose parameters all have
// a default, never one without parameters.
func (si *SchemaInfo) FindFunctionFor(name string, keys []string, raw string) (*Function, error) {
	if si == nil {
		return nil, nil
	}
	var found, fallback []Function
	for _, f := range si.cachedFunctions[name] {
		if u := f.singleUnnamed(); u != nil {
			if raw != "" && rawFills(raw, u.Type) {
				fallback = append(fallback, f)
			}
			continue
		}
		if raw != "" && raw != "json" && len(f.inputArguments()) == 0 {
			continue
		}
		if f.acceptsArguments(keys) {
			found = append(found, f)
		}
	}
	if len(found) == 0 {
		found = fallback
	}
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return &found[0], nil
	}
	signatures := make([]string, len(found))
	for i, f := range found {
		args := make([]string, 0, len(f.Arguments))
		for _, a := range f.inputArguments() {
			args = append(args, a.Name+" => "+a.Type)
		}
		signatures[i] = f.Schema + "." + f.Name + "(" + strings.Join(args, ", ") + ")"
	}
	return nil, &AmbiguousFunctionError{
		"Could not choose the best candidate function between: " + strings.Join(signatures, ", "),
		"Try renaming the parameters or the function itself in the database so function overloading can be resolved",
	}
}

// rawFills reports whether a body of type raw (see RawBody) can fill an
// unnamed parameter of type typ.
func rawFills(raw, typ string) bool {
	switch raw {
	case "json":
		return typ == "json" || typ == "jsonb"
	case "text", "xml", "bytea":
		return typ == raw
	}
	return false
}

// singleUnnamed returns the only input argument of f when it has no name,
// and nil otherwise.
func (f *Function) singleUnnamed() *Argument {
	inputs := f.inputArguments()
	if len(inputs) == 1 && inputs[0].Name == "" {
		return &inputs[0]
	}
	return nil
}

// returnsRecord reports whether f returns record or setof record with no
// OUT parameter to name the columns. PostgREST takes such a result as a
// scalar: each row is one value, which serializes as a JSON object.
func (f *Function) returnsRecord() bool {
	return f.ReturnTypeId == recordOID && !f.HasOut
}

// inputArguments returns the arguments a call passes: IN, INOUT and VARIADIC
// (mode 0 when proargmodes is NULL, all IN). A function with no argument
// comes from the query with one empty argument, of type 0, which is skipped.
func (f *Function) inputArguments() []Argument {
	var inputs []Argument
	for _, a := range f.Arguments {
		if a.TypeId == 0 {
			continue
		}
		switch a.Mode {
		case 0, 'i', 'b', 'v':
			inputs = append(inputs, a)
		}
	}
	return inputs
}

// acceptsArguments reports whether a call with the argument names keys can
// invoke f, as PostgREST's matchesParams: each key names an input argument
// and each input argument without a default (all but the last ArgDefaults)
// has a key. No key matches a function with no argument or defaults for all.
func (f *Function) acceptsArguments(keys []string) bool {
	given := make(map[string]bool, len(keys))
	for _, k := range keys {
		given[k] = true
	}
	inputs := f.inputArguments()
	required := len(inputs) - f.ArgDefaults
	matched := 0
	for i, a := range inputs {
		if given[a.Name] {
			matched++
		} else if i < required {
			return false
		}
	}
	return matched == len(given)
}

// compareOverloads orders two overloads of a name as PostgREST's Ord Routine
// (Routine.hs), which the message of an AmbiguousFunctionError follows:
// fewer input arguments first, then by the arguments' names, types,
// requiredness and variadicity. PostgREST compares the functions' comments
// before the arguments; they are not cached, and do not take part here.
func compareOverloads(f1, f2 *Function) int {
	a1, a2 := f1.inputArguments(), f2.inputArguments()
	if c := cmp.Compare(len(a1), len(a2)); c != 0 {
		return c
	}
	r1, r2 := len(a1)-f1.ArgDefaults, len(a2)-f2.ArgDefaults
	for i := range a1 {
		if c := cmp.Or(
			cmp.Compare(a1[i].Name, a2[i].Name),
			cmp.Compare(a1[i].Type, a2[i].Type),
			compareBool(i < r1, i < r2),
			compareBool(a1[i].Mode == 'v', a2[i].Mode == 'v'),
		); c != 0 {
			return c
		}
	}
	return 0
}

// compareBool orders false before true, as Haskell's Ord Bool
func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	default:
		return 1
	}
}

// withCallColumns returns si for a call to f: a copy that knows the
// array and composite types of the output columns, read through the
// alias t of the call, or si itself when there are none. The columns are
// the OUT and TABLE parameters of f, or the columns of the table
// schema.table that f returns, or pgrst_scalar for a record (see
// BuildExecute). A JSON path on such a column needs to_jsonb (see toJson),
// as in PostgREST (Plan.hs resolveTypeOrUnknown).
func (si *SchemaInfo) withCallColumns(f *Function, table, schema string) *SchemaInfo {
	if si == nil || f == nil {
		return si
	}
	var cols map[string]ColumnType
	if f.returnsRecord() {
		cols = map[string]ColumnType{"pgrst_scalar": {Name: "pgrst_scalar", Type: "record", IsComposite: true}}
	} else if table != "" {
		for _, ct := range si.cachedColumnTypes[_s(table, schema)] {
			if ct.IsArray || ct.IsComposite {
				cols = si.cachedColumnTypes[_s(table, schema)]
				break
			}
		}
	} else if f.HasOut {
		for _, a := range f.Arguments {
			if a.Mode != 'o' && a.Mode != 'b' && a.Mode != 't' {
				continue
			}
			typ := si.GetTypeById(a.TypeId)
			if typ == nil || (!typ.IsArray && !typ.IsComposite && !typ.IsTable) {
				continue
			}
			if cols == nil {
				cols = map[string]ColumnType{}
			}
			cols[a.Name] = ColumnType{Name: a.Name, Type: a.Type, IsArray: typ.IsArray, IsComposite: !typ.IsArray}
		}
	}
	if cols == nil {
		return si
	}
	c := *si
	c.callColumnTypes = map[string]map[string]ColumnType{_s("", ""): cols, _s("t", ""): cols}
	return &c
}
