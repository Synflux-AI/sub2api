package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// VideoTask 是一次异步视频生成任务的账务与状态源（Grok / Muse / Seedance）。
// 任务创建时写入归属、账号绑定与冻结的单价快照，后台结算 worker 独立跟踪上游状态并结算；
// 取代原先存放在 Redis 的 pending 快照、一次性计费抢占与任务账号绑定。
type VideoTask struct {
	ent.Schema
}

func (VideoTask) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "video_tasks"},
	}
}

func (VideoTask) Fields() []ent.Field {
	return []ent.Field{
		field.String("provider").MaxLen(32).Immutable(),
		// task_key 是对外任务 ID（Grok 为上游 request_id，Muse 为 vid_…，Seedance 为 seedance:<id>）。
		field.String("task_key").MaxLen(255).Optional().Nillable(),
		field.String("upstream_task_id").Optional().Nillable().MaxLen(255),
		// local_id 创建前生成，用于冻结额度的幂等键，不对外。
		field.String("local_id").MaxLen(64).Immutable(),
		field.Int64("user_id"),
		field.Int64("api_key_id"),
		field.Int64("group_id").Optional().Nillable(),
		field.Int64("account_id").Optional().Nillable(),
		field.Int64("subscription_id").Optional().Nillable(),
		field.String("status").MaxLen(32).Default("creating"),
		field.String("upstream_status").Optional().Nillable().MaxLen(64),
		field.String("model").MaxLen(128),
		field.String("billing_model").MaxLen(128).Default(""),
		field.String("upstream_model").MaxLen(128).Default(""),
		field.String("original_model").MaxLen(128).Default(""),
		// billing_mode: per_second / token
		field.String("billing_mode").MaxLen(32).Default("per_second"),
		field.String("requested_resolution").MaxLen(16).Default(""),
		field.Int("requested_duration_seconds").Default(0),
		field.Int("duration_max_seconds").Default(0),
		field.JSON("price_snapshot", map[string]any{}),
		field.JSON("request_snapshot", map[string]any{}),
		field.Float("hold_amount").SchemaType(map[string]string{dialect.Postgres: "decimal(20,10)"}).Default(0),
		// hold_state: none / held / captured / released
		field.String("hold_state").MaxLen(16).Default("none"),
		field.JSON("observed_units", map[string]any{}).Optional(),
		field.JSON("settled_cost", map[string]any{}).Optional(),
		field.Int("attempts").Default(0),
		field.Time("next_attempt_at").Default(time.Now).SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
		field.String("last_error").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "text"}),
		field.String("release_reason").Optional().Nillable().MaxLen(64),
		field.Time("created_at").Immutable().Default(time.Now).SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
		field.Time("upstream_created_at").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
		field.Time("terminal_at").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
		field.Time("settled_at").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now).SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
	}
}

func (VideoTask) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("provider", "task_key").Unique().Annotations(entsql.IndexWhere("task_key IS NOT NULL")),
		index.Fields("local_id").Unique(),
		index.Fields("next_attempt_at").Annotations(entsql.IndexWhere("status IN ('creating','pending','settling')")),
		index.Fields("user_id", "api_key_id", "provider"),
		index.Fields("status"),
	}
}
