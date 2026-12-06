-- 257_account_reserved_users.sql
-- 账号保留用户名单：名单不为空时，只有名单内的用户能被调度到这个账号；名单为空时账号对分组内所有用户开放。
-- 名单只做过滤，不改变调度顺序。影子账号（parent_account_id 非空）在读取时继承母账号的名单，自身不存名单。
-- 用户和账号都是软删除：软删用户的行留在名单里，名单不会因为删用户而悄悄变空；硬删除时随外键级联清除。

CREATE TABLE IF NOT EXISTS account_reserved_users (
    account_id BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    user_id    BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (account_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_account_reserved_users_user_id ON account_reserved_users (user_id);
