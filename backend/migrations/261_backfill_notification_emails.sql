WITH locked_users AS (
    SELECT id, email, signup_source, balance_notify_extra_emails FROM users
    WHERE balance_notify_extra_emails NOT IN ('', '[]')
    ORDER BY id FOR UPDATE
)
INSERT INTO user_notification_emails (user_id, email, verified, disabled)
SELECT owner.id, extra.email, extra.verified, extra.disabled
FROM locked_users AS owner
CROSS JOIN LATERAL legacy_notification_emails(owner.balance_notify_extra_emails) AS extra
WHERE extra.email <> notification_primary_email(owner.signup_source, owner.email)
ON CONFLICT (user_id, email) DO NOTHING;
