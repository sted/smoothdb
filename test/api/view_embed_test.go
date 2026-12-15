package test_api

import (
	"testing"

	"github.com/sted/smoothdb/test"
)

// viewEmbedFixture has the shape of the CollHub view collhub.document_full
// (card 38998 view-embed), in a schema that is not the default one. The view
// document_full reads the view document_core. document_core joins the table
// document to principal and document_type for names, with column aliases, and
// both views set security_invoker. The table document has single-column
// foreign keys, two of them to the same table, a composite foreign key to
// itself, and a composite foreign key that references it (remote_binding).
// document_type has foreign keys back to document, so document and
// document_type have more than one relationship. document_simple is the
// control: a plain view of the same table. document_twice selects two
// foreign key columns twice, under a second name.
const viewEmbedFixture = `
	DROP SCHEMA IF EXISTS view_embed CASCADE;
	CREATE SCHEMA view_embed;
	CREATE TABLE view_embed.principal (id int PRIMARY KEY, name text NOT NULL);
	CREATE TABLE view_embed.collection (id int PRIMARY KEY, name text NOT NULL);
	CREATE TABLE view_embed.document_type (
		id int PRIMARY KEY,
		name text NOT NULL,
		mime_type text NOT NULL,
		template_doc_id bigint,
		content_doc_id bigint
	);
	CREATE TABLE view_embed.document (
		id bigint PRIMARY KEY,
		parent_id bigint,
		collection_id int NOT NULL REFERENCES view_embed.collection (id),
		type_id int NOT NULL REFERENCES view_embed.document_type (id),
		created_by int REFERENCES view_embed.principal (id),
		modified_by int REFERENCES view_embed.principal (id),
		target_id bigint REFERENCES view_embed.document (id),
		name text NOT NULL,
		UNIQUE (collection_id, id),
		CONSTRAINT document_collection_id_parent_id_fkey
			FOREIGN KEY (collection_id, parent_id) REFERENCES view_embed.document (collection_id, id)
	);
	ALTER TABLE view_embed.document_type
		ADD CONSTRAINT document_type_template_doc_id_fkey
			FOREIGN KEY (template_doc_id) REFERENCES view_embed.document (id),
		ADD CONSTRAINT document_type_content_doc_id_fkey
			FOREIGN KEY (content_doc_id) REFERENCES view_embed.document (id);
	CREATE TABLE view_embed.comment (
		id int PRIMARY KEY,
		document_id bigint NOT NULL REFERENCES view_embed.document (id),
		body text
	);
	CREATE TABLE view_embed.remote_binding (
		document_id bigint PRIMARY KEY,
		collection_id int NOT NULL,
		item_id text,
		FOREIGN KEY (collection_id, document_id) REFERENCES view_embed.document (collection_id, id)
	);
	CREATE VIEW view_embed.document_core WITH (security_invoker = 'true') AS
		SELECT d.id, d.parent_id, d.collection_id, d.type_id, d.created_by, d.modified_by, d.name,
			p_created.name AS creator,
			p_modified.name AS modifier,
			dt.name AS type_name,
			dt.mime_type,
			d.target_id
		FROM view_embed.document d
			LEFT JOIN view_embed.principal p_created ON d.created_by = p_created.id
			LEFT JOIN view_embed.principal p_modified ON d.modified_by = p_modified.id
			LEFT JOIN view_embed.document_type dt ON d.type_id = dt.id;
	CREATE VIEW view_embed.document_full WITH (security_invoker = 'true') AS
		SELECT id, parent_id, collection_id, type_id, created_by, modified_by, name,
			creator, modifier, type_name, mime_type,
			NULL::real AS score,
			'[]'::jsonb AS chunks,
			target_id
		FROM view_embed.document_core d;
	CREATE VIEW view_embed.document_simple AS
		SELECT id, collection_id, type_id, name FROM view_embed.document;
	CREATE VIEW view_embed.document_twice AS
		SELECT id, collection_id, collection_id AS home_id, type_id, type_id AS kind_id, name
		FROM view_embed.document;
	CREATE TABLE view_embed.member (id int PRIMARY KEY, name text NOT NULL);
	CREATE TABLE view_embed.member_hierarchy (
		parent_id int NOT NULL REFERENCES view_embed.member (id),
		child_id int NOT NULL REFERENCES view_embed.member (id),
		PRIMARY KEY (parent_id, child_id)
	);
	INSERT INTO view_embed.member VALUES (1, 'group'), (2, 'ada'), (3, 'bob'), (4, 'parent group');
	INSERT INTO view_embed.member_hierarchy VALUES (1, 2), (1, 3), (4, 1);
	INSERT INTO view_embed.principal VALUES (1, 'ada'), (2, 'bob');
	INSERT INTO view_embed.collection VALUES (10, 'main'), (20, 'other');
	INSERT INTO view_embed.document_type VALUES (1, 'note', 'text/markdown'), (2, 'task', 'text/markdown');
	INSERT INTO view_embed.document VALUES
		(100, NULL, 10, 1, 1, 2, NULL, 'root'),
		(101, 100, 10, 2, 1, 1, NULL, 'child'),
		(102, NULL, 20, 1, 2, 2, 100, 'shortcut');
	UPDATE view_embed.document_type SET template_doc_id = 100 WHERE id = 2;
	INSERT INTO view_embed.comment VALUES (1, 100, 'first'), (2, 100, 'second'), (3, 101, 'third');
	INSERT INTO view_embed.remote_binding VALUES (100, 10, 'item-a'), (102, 20, 'item-c');`

// TestViewEmbedThroughJoinedView: a view embeds the relations of its base
// table when its columns trace to the foreign key columns, also through a
// second view, a join and column aliases (card 38998 view-embed). The
// expected bodies are the answers of PostgREST 16.4, run live on this
// fixture. The requests on the table document and on the view
// document_simple are the controls.
func TestViewEmbedThroughJoinedView(t *testing.T) {
	execSQLAndReload(t, viewEmbedFixture)

	testConfig := test.Config{
		BaseUrl: "http://localhost:8082/api/dbtest",
		CommonHeaders: test.Headers{"Authorization": {adminToken},
			"Accept-Profile": {"view_embed"}},
	}
	tests := []test.Test{
		{
			Description: "control: the table embeds a parent by its foreign key column",
			Query:       "/document?select=id,document_type!type_id(name)&order=id",
			Expected:    `[{"id":100,"document_type":{"name":"note"}},{"id":101,"document_type":{"name":"task"}},{"id":102,"document_type":{"name":"note"}}]`,
			Status:      200,
		},
		{
			Description: "control: a plain view of the table embeds the same parent",
			Query:       "/document_simple?select=id,document_type!type_id(name)&order=id",
			Expected:    `[{"id":100,"document_type":{"name":"note"}},{"id":101,"document_type":{"name":"task"}},{"id":102,"document_type":{"name":"note"}}]`,
			Status:      200,
		},
		{
			Description: "the joined view embeds a parent that it also joins (to-one, column hint)",
			Query:       "/document_full?select=id,document_type!type_id(name)&order=id",
			Expected:    `[{"id":100,"document_type":{"name":"note"}},{"id":101,"document_type":{"name":"task"}},{"id":102,"document_type":{"name":"note"}}]`,
			Status:      200,
		},
		{
			Description: "the joined view embeds a parent by the constraint name",
			Query:       "/document_full?select=id,document_type!document_type_id_fkey(name)&order=id",
			Expected:    `[{"id":100,"document_type":{"name":"note"}},{"id":101,"document_type":{"name":"task"}},{"id":102,"document_type":{"name":"note"}}]`,
			Status:      200,
		},
		{
			Description: "the joined view embeds a parent without a hint when one relationship exists",
			Query:       "/document_full?select=id,collection(name)&order=id",
			Expected:    `[{"id":100,"collection":{"name":"main"}},{"id":101,"collection":{"name":"main"}},{"id":102,"collection":{"name":"other"}}]`,
			Status:      200,
		},
		{
			Description: "the joined view embeds two parents of the same table by their columns",
			Query:       "/document_full?select=id,creator:principal!created_by(name),modifier:principal!modified_by(name)&order=id",
			Expected:    `[{"id":100,"creator":{"name":"ada"},"modifier":{"name":"bob"}},{"id":101,"creator":{"name":"ada"},"modifier":{"name":"ada"}},{"id":102,"creator":{"name":"bob"},"modifier":{"name":"bob"}}]`,
			Status:      200,
		},
		{
			Description: "the joined view embeds its children (to-many)",
			Query:       "/document_full?select=id,comment(body)&order=id",
			Expected:    `[{"id":100,"comment":[{"body":"first"},{"body":"second"}]},{"id":101,"comment":[{"body":"third"}]},{"id":102,"comment":[]}]`,
			Status:      200,
		},
		{
			Description: "the joined view embeds the children of a composite foreign key",
			Query:       "/document_full?select=id,remote_binding(item_id)&order=id",
			Expected:    `[{"id":100,"remote_binding":[{"item_id":"item-a"}]},{"id":101,"remote_binding":[]},{"id":102,"remote_binding":[{"item_id":"item-c"}]}]`,
			Status:      200,
		},
		{
			Description: "a table embeds the joined view as its parent",
			Query:       "/comment?select=id,document_full(name)&order=id",
			Expected:    `[{"id":1,"document_full":{"name":"root"}},{"id":2,"document_full":{"name":"root"}},{"id":3,"document_full":{"name":"child"}}]`,
			Status:      200,
		},
		{
			Description: "a table embeds the joined view through a composite foreign key",
			Query:       "/remote_binding?select=item_id,document_full(name)&order=document_id",
			Expected:    `[{"item_id":"item-a","document_full":{"name":"root"}},{"item_id":"item-c","document_full":{"name":"shortcut"}}]`,
			Status:      200,
		},
		// document_type references document twice, so the view has three
		// relationships to it, as the table has. PostgREST 16.4 answers 300
		// PGRST201 for both.
		{
			Description: "control: the table has more than one relationship to document_type",
			Query:       "/document?select=id,document_type(name)",
			Status:      300,
		},
		{
			Description: "the joined view has the same relationships, so the embed needs a hint",
			Query:       "/document_full?select=id,document_type(name)",
			Status:      300,
		},
		// In a self-relationship the hint names the referencing column of
		// the children, never the constraint (Plan.hs findRel, relIsSelf).
		{
			Description: "the joined view embeds its own children by the referencing column",
			Query:       "/document_full?select=id,shortcuts:document_full!target_id(id)&order=id",
			Expected:    `[{"id":100,"shortcuts":[{"id":102}]},{"id":101,"shortcuts":[]},{"id":102,"shortcuts":[]}]`,
			Status:      200,
		},
		{
			Description: "a constraint name is not a hint in a self-relationship of the view",
			Query:       "/document_full?select=id,shortcuts:document_full!document_target_id_fkey(id)",
			Status:      400,
		},
		{
			Description: "a composite self foreign key cannot be named by a hint",
			Query:       "/document?select=id,children:document!document_collection_id_parent_id_fkey(id)",
			Status:      400,
		},
		// A column as the embed name selects every relationship of that
		// single foreign key column, and a constraint name every relationship
		// of that constraint, both only to a table (Plan.hs findRel). The
		// bodies are those of PostgREST 16.4 on this fixture.
		{
			Description: "the column of a self foreign key names the parent",
			Query:       "/document?select=id,target_id(id)&id=eq.102",
			Expected:    `[{"id":102,"target_id":{"id":100}}]`,
			Status:      200,
		},
		{
			Description: "the column of the view reaches the table and the view itself",
			Query:       "/document_full?select=id,target_id(id)",
			Expected:    `{"code":"PGRST201","details":[{"cardinality":"many-to-one","embedding":"document_full with document","relationship":"document_target_id_fkey using document_full(target_id) and document(id)"},{"cardinality":"many-to-one","embedding":"document_full with document_full","relationship":"document_target_id_fkey using document_full(target_id) and document_full(id)"}],"hint":"Try changing 'target_id' to one of the following: 'document!document_target_id_fkey', 'document_full!document_target_id_fkey'. Find the desired relationship in the 'details' key.","message":"Could not embed because more than one relationship was found for 'document_full' and 'target_id'"}`,
			Status:      300,
		},
		{
			Description: "the column of the view names the table, not a view over it",
			Query:       "/document_full?select=id,collection_id(id)&id=eq.100",
			Expected:    `[{"id":100,"collection_id":{"id":10}}]`,
			Status:      200,
		},
		{
			Description: "a referenced column of several foreign keys is ambiguous",
			Query:       "/document?select=id,id(id)&id=eq.100",
			Expected:    `{"code":"PGRST201","details":[{"cardinality":"one-to-many","embedding":"document with comment","relationship":"comment_document_id_fkey using document(id) and comment(document_id)"},{"cardinality":"one-to-many","embedding":"document with document_type","relationship":"document_type_content_doc_id_fkey using document(id) and document_type(content_doc_id)"},{"cardinality":"one-to-many","embedding":"document with document_type","relationship":"document_type_template_doc_id_fkey using document(id) and document_type(template_doc_id)"}],"hint":"Try changing 'id' to one of the following: 'comment!comment_document_id_fkey', 'document_type!document_type_content_doc_id_fkey', 'document_type!document_type_template_doc_id_fkey'. Find the desired relationship in the 'details' key.","message":"Could not embed because more than one relationship was found for 'document' and 'id'"}`,
			Status:      300,
		},
		{
			Description: "a constraint name is not an embed name in a self-relationship",
			Query:       "/document?select=id,document_target_id_fkey(id)",
			Status:      400,
		},
	}
	test.Execute(t, testConfig, tests)
	execSQLAndReload(t, `DROP SCHEMA view_embed CASCADE`)
}

// TestViewEmbedDoubledColumn: a view that selects a foreign key column twice
// has one relationship for each of the two view columns, as in PostgREST
// (SchemaCache.hs, addViewM2OAndO2ORels and expandKeyDepCols). A composite
// foreign key gets one relationship for each combination of view columns.
// The view had no relationship for such a foreign key: an embed answered
// 400 PGRST200. The expected answers are those of PostgREST 16.4, run live
// on this fixture.
func TestViewEmbedDoubledColumn(t *testing.T) {
	execSQLAndReload(t, viewEmbedFixture)

	testConfig := test.Config{
		BaseUrl: "http://localhost:8082/api/dbtest",
		CommonHeaders: test.Headers{"Authorization": {adminToken},
			"Accept-Profile": {"view_embed"}},
	}
	types := `[{"id":100,"document_type":{"name":"note"}},{"id":101,"document_type":{"name":"task"}},{"id":102,"document_type":{"name":"note"}}]`
	children := `[{"id":1,"document_twice":[{"id":100},{"id":102}]},{"id":2,"document_twice":[{"id":101}]}]`
	tests := []test.Test{
		{
			Description: "control: a foreign key that the view selects once embeds",
			Query:       "/document_twice?select=id,comment(body)&order=id",
			Expected:    `[{"id":100,"comment":[{"body":"first"},{"body":"second"}]},{"id":101,"comment":[{"body":"third"}]},{"id":102,"comment":[]}]`,
			Status:      200,
		},
		{
			Description: "the hint by the first view column selects its relationship",
			Query:       "/document_twice?select=id,document_type!type_id(name)&order=id",
			Expected:    types,
			Status:      200,
		},
		{
			Description: "the hint by the second view column selects its relationship",
			Query:       "/document_twice?select=id,document_type!kind_id(name)&order=id",
			Expected:    types,
			Status:      200,
		},
		{
			Description: "the view column as the embed name selects its relationship",
			Query:       "/document_twice?select=id,kind_id(name)&order=id",
			Expected:    `[{"id":100,"kind_id":{"name":"note"}},{"id":101,"kind_id":{"name":"task"}},{"id":102,"kind_id":{"name":"note"}}]`,
			Status:      200,
		},
		{
			Description: "the constraint name matches the two relationships",
			Query:       "/document_twice?select=id,document_type!document_type_id_fkey(name)",
			Status:      300,
		},
		{
			Description: "without a hint the embed of the parent is ambiguous",
			Query:       "/document_twice?select=id,collection(name)",
			Status:      300,
		},
		{
			Description: "the hint by the second view column embeds the parent",
			Query:       "/document_twice?select=id,collection!home_id(name)&order=id",
			Expected:    `[{"id":100,"collection":{"name":"main"}},{"id":101,"collection":{"name":"main"}},{"id":102,"collection":{"name":"other"}}]`,
			Status:      200,
		},
		{
			Description: "the parent embeds the view by the first view column (to-many)",
			Query:       "/document_type?select=id,document_twice!type_id(id)&order=id",
			Expected:    children,
			Status:      200,
		},
		{
			Description: "the parent embeds the view by the second view column (to-many)",
			Query:       "/document_type?select=id,document_twice!kind_id(id)&order=id",
			Expected:    children,
			Status:      200,
		},
		// collection_id is in the view twice, so the composite foreign key
		// (collection_id, id) has two relationships
		{
			Description: "a composite foreign key has one relationship per combination",
			Query:       "/document_twice?select=id,remote_binding(item_id)",
			Status:      300,
		},
		{
			Description: "a composite foreign key from a table to the view has one relationship per combination",
			Query:       "/remote_binding?select=item_id,document_twice(name)",
			Status:      300,
		},
	}
	test.Execute(t, testConfig, tests)
	execSQLAndReload(t, `DROP SCHEMA view_embed CASCADE`)
}

// TestSelfManyToManyHint: a many-to-many of a table to itself, through a
// junction with two foreign keys to it, embeds by the constraint of the
// junction. CollHub reads the members and the memberships of a group so
// (principal!principal_hierarchy_parent_id_fkey). PostgREST 16.4 has no
// many-to-many of a table to itself and answers 400 PGRST200. The rule that
// a constraint is not a hint in a self-relationship (card 38998 view-embed)
// applies to a foreign key of the table to itself only, and leaves this
// relationship as it is.
func TestSelfManyToManyHint(t *testing.T) {
	execSQLAndReload(t, viewEmbedFixture)

	testConfig := test.Config{
		BaseUrl: "http://localhost:8082/api/dbtest",
		CommonHeaders: test.Headers{"Authorization": {adminToken},
			"Accept-Profile": {"view_embed"}},
	}
	tests := []test.Test{
		{
			Description: "the junction constraint of the parent names the members",
			Query:       "/member?select=id,members:member!member_hierarchy_parent_id_fkey(id)&order=id",
			Expected:    `[{"id":1,"members":[{"id":2},{"id":3}]},{"id":2,"members":[]},{"id":3,"members":[]},{"id":4,"members":[{"id":1}]}]`,
			Status:      200,
		},
		{
			Description: "the junction constraint of the child names the memberships",
			Query:       "/member?select=id,memberships:member!member_hierarchy_child_id_fkey(id)&order=id",
			Expected:    `[{"id":1,"memberships":[{"id":4}]},{"id":2,"memberships":[{"id":1}]},{"id":3,"memberships":[{"id":1}]},{"id":4,"memberships":[]}]`,
			Status:      200,
		},
	}
	test.Execute(t, testConfig, tests)
	execSQLAndReload(t, `DROP SCHEMA view_embed CASCADE`)
}
