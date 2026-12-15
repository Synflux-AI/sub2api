CREATE TABLE notification_email_cutover (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    enabled boolean NOT NULL DEFAULT false
);
INSERT INTO notification_email_cutover DEFAULT VALUES;

CREATE FUNCTION guard_notification_email_write() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    active boolean;
BEGIN
    SELECT enabled INTO STRICT active FROM notification_email_cutover WHERE singleton FOR SHARE;
    IF active AND current_setting('sub2api.notification_writer', true) IS DISTINCT FROM 'v2' THEN
        RAISE EXCEPTION 'legacy notification email write rejected' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER guard_notification_email_write
BEFORE UPDATE OF balance_notify_extra_emails ON users
FOR EACH ROW WHEN (OLD.balance_notify_extra_emails IS DISTINCT FROM NEW.balance_notify_extra_emails)
EXECUTE FUNCTION guard_notification_email_write();
