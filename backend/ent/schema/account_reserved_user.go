package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// AccountReservedUser holds the edge schema for the account_reserved_users relationship:
// when an account has any rows here, only those users can be scheduled onto it.
type AccountReservedUser struct {
	ent.Schema
}

func (AccountReservedUser) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "account_reserved_users"},
		// Composite primary key: (account_id, user_id).
		field.ID("account_id", "user_id"),
	}
}

func (AccountReservedUser) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("account_id"),
		field.Int64("user_id"),
		field.Time("created_at").
			Immutable().
			Default(time.Now).
			SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
	}
}

func (AccountReservedUser) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("account", Account.Type).
			Unique().
			Required().
			Field("account_id"),
		edge.To("user", User.Type).
			Unique().
			Required().
			Field("user_id"),
	}
}

func (AccountReservedUser) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("user_id"),
	}
}
