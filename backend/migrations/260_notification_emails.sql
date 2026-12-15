CREATE TABLE user_notification_emails (
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    email text NOT NULL,
    verified boolean NOT NULL,
    disabled boolean NOT NULL,
    PRIMARY KEY (user_id, email)
);

CREATE TABLE notification_email_requests (
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    email text NOT NULL,
    request_id uuid NOT NULL UNIQUE,
    is_code boolean NOT NULL,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    token_digest bytea NOT NULL CHECK (octet_length(token_digest) = 32),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, email)
);

CREATE TABLE notification_email_send_limits (
    address_digest bytea PRIMARY KEY CHECK (octet_length(address_digest) = 32),
    last_sent_at timestamptz NOT NULL,
    sent_count smallint NOT NULL CHECK (sent_count BETWEEN 1 AND 5)
);

CREATE FUNCTION notification_email_key(address text) RETURNS text
LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT lower(regexp_replace(address, '^[[:space:]]+|[[:space:]]+$', '', 'g'))
$$;

CREATE FUNCTION notification_primary_email(source text, address text) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN source = 'email' THEN notification_email_key(address) ELSE '' END
$$;

CREATE FUNCTION legacy_notification_emails(raw_entries text)
RETURNS TABLE(email text, verified boolean, disabled boolean)
LANGUAGE plpgsql AS $$
DECLARE
    entries jsonb;
BEGIN
    IF raw_entries IS NULL OR raw_entries IN ('', '[]') THEN
        RETURN;
    END IF;
    BEGIN
        entries := raw_entries::jsonb;
    EXCEPTION WHEN data_exception THEN
        RETURN;
    END;
    IF jsonb_typeof(entries) <> 'array' THEN
        RETURN;
    END IF;
    IF EXISTS (
        SELECT FROM jsonb_array_elements(entries) AS item
        WHERE jsonb_typeof(item) NOT IN ('null', jsonb_typeof(entries->0))
           OR jsonb_typeof(item->'email') NOT IN ('null', 'string')
           OR jsonb_typeof(item->'verified') NOT IN ('null', 'boolean')
           OR jsonb_typeof(item->'disabled') NOT IN ('null', 'boolean')
    ) THEN
        RETURN;
    END IF;
    RETURN QUERY
    WITH parsed AS (
        SELECT notification_email_key(CASE WHEN jsonb_typeof(item) = 'string' THEN item #>> '{}'
                    WHEN jsonb_typeof(item->'email') = 'string' THEN item->>'email' END) AS address,
               (item->'verified' = 'true'::jsonb) IS TRUE AS is_verified,
               (item->'disabled' = 'true'::jsonb) IS TRUE AS is_disabled
        FROM jsonb_array_elements(entries) AS item
    )
    SELECT address, bool_or(is_verified),
           CASE WHEN bool_or(is_verified) THEN bool_and(is_disabled) FILTER (WHERE is_verified)
                ELSE bool_or(is_disabled) END
    FROM parsed WHERE octet_length(address) BETWEEN 1 AND 1024
    GROUP BY address;
END;
$$;

CREATE FUNCTION sync_user_notification_emails() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' AND NEW.balance_notify_extra_emails IN ('', '[]') THEN
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        IF OLD.email IS NOT DISTINCT FROM NEW.email
           AND OLD.signup_source IS NOT DISTINCT FROM NEW.signup_source
           AND OLD.balance_notify_extra_emails IS NOT DISTINCT FROM NEW.balance_notify_extra_emails
           AND OLD.deleted_at IS NOT DISTINCT FROM NEW.deleted_at THEN
            RETURN NEW;
        END IF;
        DELETE FROM notification_email_requests AS pending
        WHERE pending.user_id = NEW.id AND (
            NEW.deleted_at IS NOT NULL OR pending.email = notification_primary_email(NEW.signup_source, NEW.email)
            OR (EXISTS (SELECT 1 FROM user_notification_emails AS prev
                        WHERE prev.user_id = NEW.id AND prev.email = pending.email)
                AND NOT EXISTS (SELECT 1 FROM legacy_notification_emails(NEW.balance_notify_extra_emails) AS curr
                                WHERE curr.email = pending.email AND NOT curr.verified))
        );
        DELETE FROM user_notification_emails WHERE user_id = NEW.id;
    END IF;
    INSERT INTO user_notification_emails (user_id, email, verified, disabled)
    SELECT NEW.id, email, verified, disabled FROM legacy_notification_emails(NEW.balance_notify_extra_emails)
    WHERE email <> notification_primary_email(NEW.signup_source, NEW.email);
    DELETE FROM notification_email_requests AS pending USING user_notification_emails AS curr
    WHERE pending.user_id = NEW.id AND curr.user_id = NEW.id AND curr.email = pending.email AND curr.verified;
    RETURN NEW;
END;
$$;

CREATE TRIGGER sync_user_notification_emails
AFTER INSERT OR UPDATE OF email, signup_source, balance_notify_extra_emails, deleted_at ON users
FOR EACH ROW EXECUTE FUNCTION sync_user_notification_emails();
