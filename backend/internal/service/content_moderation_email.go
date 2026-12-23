package service

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	gocache "github.com/patrickmn/go-cache"
)

// 同一进程的异步审核与上游回调共享服务端请求随机数和轮次。
var moderationMailClaims = gocache.New(24*time.Hour, time.Hour)
var moderationMailMu sync.Mutex

func claimModerationMail(id, event string) bool {
	priority := 1
	switch event {
	case NotificationEmailEventContentModerationAPIKeyDisabled:
		priority = 2
	case NotificationEmailEventContentModerationDisabled:
		priority = 3
	}
	moderationMailMu.Lock()
	defer moderationMailMu.Unlock()
	previous, _ := moderationMailClaims.Get(id)
	if claimed, ok := previous.(int); ok && claimed >= priority {
		return false
	}
	moderationMailClaims.Set(id, priority, gocache.DefaultExpiration)
	return true
}

type ModerationMailStatus struct {
	Mask                              string
	Admin, AccountDisabled, KeyActive bool
}

func moderationEventForLog(cfg *ContentModerationConfig, l *ContentModerationLog) (event string, suppressed bool) {
	if !l.Flagged || l.Mode == ContentModerationModeCyberLogOnly || l.Mode == ContentModerationModeRiskControlLogOnly {
		return "", false
	}
	switch l.AutoBannedScope {
	case "user":
		return NotificationEmailEventContentModerationDisabled, !cfg.emailOnAutoBanEnabled()
	case "api_key":
		return NotificationEmailEventContentModerationAPIKeyDisabled, !cfg.emailOnAutoBanEnabled()
	}
	if !cfg.EmailOnHit {
		return "", false
	}
	if l.Action == ContentModerationActionCyberPolicy {
		return NotificationEmailEventCyberPolicyNotice, false
	}
	return NotificationEmailEventContentModerationViolation, false
}

func moderationEvent(cfg *ContentModerationConfig, l *ContentModerationLog) string {
	event, suppressed := moderationEventForLog(cfg, l)
	if suppressed {
		return ""
	}
	return event
}

func (s *ContentModerationService) sendFlaggedNotificationSideEffects(ctx context.Context, cfg *ContentModerationConfig, l *ContentModerationLog) {
	if cfg == nil || s.emailService == nil || strings.TrimSpace(l.UserEmail) == "" {
		return
	}
	event, suppressed := moderationEventForLog(cfg, l)
	if event == "" || (l.PenaltyID != "" && !claimModerationMail(l.PenaltyID, event)) {
		return
	}
	if suppressed {
		l.EmailSent = false
		return
	}
	if isModerationAggregatedEvent(event) {
		decision := s.acquireModerationEmailSlot(ctx, cfg, event, l)
		if decision != ModerationEmailDecisionSendNow {
			l.EmailSent = false
			slog.Info("content_moderation.email_suppressed",
				"log_id", l.ID,
				"user_id", contentModerationEmailUserID(l),
				"event", event,
				"category", moderationEmailCategoryKey(l),
				"decision", decision)
			return
		}
	}
	err := s.sendModerationEmail(ctx, event, cfg, l)
	l.EmailSent = err == nil
	if err != nil {
		slog.Warn("content_moderation.email_failed", "log_id", l.ID, "event", event, "error", err)
	}
}

func (s *ContentModerationService) sendModerationEmail(ctx context.Context, event string, cfg *ContentModerationConfig, l *ContentModerationLog) error {
	return s.sendModerationEmailWithOverrides(ctx, event, cfg, l, nil)
}

func (s *ContentModerationService) sendModerationEmailWithOverrides(
	ctx context.Context,
	event string,
	cfg *ContentModerationConfig,
	l *ContentModerationLog,
	mutate func(locale string, v map[string]string),
) error {
	uid := contentModerationEmailUserID(l)
	ns := s.emailService.notificationEmailService
	locale := notificationEmailDefaultLocale
	if ns != nil {
		locale = ns.ResolveRecipientLocale(ctx, uid, l.UserEmail)
	} else if s.settingRepo != nil {
		locale = (&NotificationEmailService{settingRepo: s.settingRepo}).ResolveRecipientLocale(ctx, uid, l.UserEmail)
	}
	if repo, ok := s.repo.(interface {
		ModerationMailStatus(context.Context, int64, *int64) (ModerationMailStatus, error)
	}); ok && uid > 0 {
		if status, err := repo.ModerationMailStatus(ctx, uid, l.APIKeyID); err == nil {
			l.mailStatus = status
		}
	}
	v := moderationVariables(l, cfg, locale, l.mailStatus.Mask)
	if mutate != nil {
		mutate(locale, v)
	}
	sourceID := contentModerationEmailSourceID(l)
	if isModerationAggregatedEvent(event) {
		sourceID = ""
	}
	if ns != nil {
		err := ns.Send(ctx, NotificationEmailSendInput{
			Event: event, Locale: locale, RecipientEmail: l.UserEmail,
			RecipientName: emailRecipientName(l.UserEmail), UserID: uid,
			SourceType: "content_moderation", SourceID: sourceID, Variables: v,
		})
		if err == nil || !shouldFallbackNotificationEmail(err) {
			return err
		}
		slog.Warn("content_moderation.template_fallback", "event", event, "log_id", l.ID)
	}
	v["site_name"] = s.siteName(ctx)
	tmpl := notificationEmailOfficialTemplates[event][locale]
	mail, err := renderNotificationEmail(event, tmpl.Subject, tmpl.HTML, v, nil)
	if err != nil {
		return err
	}
	return s.emailService.SendEmail(ctx, l.UserEmail, mail.Subject, mail.HTML)
}

type moderationLocale string

func (lang moderationLocale) text(zh, en string) string {
	if lang == "zh" {
		return zh
	}
	return en
}

func (lang moderationLocale) reason(l *ContentModerationLog) string {
	r := l.Trigger
	if r.Rule == "" || r.Count <= 0 || r.Threshold <= 0 || r.Window <= 0 || l.Mode == ContentModerationModeRiskControlLogOnly || l.Mode == ContentModerationModeCyberLogOnly {
		return lang.text("当前仅作记录", "Recorded only")
	}
	n, unit := int(r.Window/time.Minute), lang.text("分钟", "min")
	if n%1440 == 0 && n > 1440 {
		n, unit = n/1440, lang.text("天", "d")
	} else if n%60 == 0 {
		n, unit = n/60, lang.text("小时", "h")
	}
	window := fmt.Sprintf("%d %s", n, unit)
	if r.Rule == "multi_key" {
		return fmt.Sprintf(lang.text("近 %s 内已有 %d 个 Key 被停用（多 Key 升级）", "Last %s · %d keys disabled (multi-key escalation)"), window, r.Count)
	}
	label := lang.text("累计命中", "total hits")
	switch r.Rule {
	case "severe":
		label = lang.text("严重违规命中", "severe hits")
	case "burst":
		label = lang.text("突发规则命中", "burst hits")
	case "account":
		label = lang.text("账号累计命中", "account hits")
	}
	summary := fmt.Sprintf(lang.text("近 %s %s %d 次", "Last %s · %s · %d"), window, label, r.Count)
	if l.AutoBannedScope != "" || r.Count >= r.Threshold {
		return summary
	}
	target := lang.text("此 Key", "this key")
	if r.Rule == "account" && !l.mailStatus.Admin {
		target = lang.text("账号", "account")
	}
	return summary + fmt.Sprintf(lang.text("（达到 %d 次将自动停用%s）", " (at %d, %s will be disabled)"), r.Threshold, target)
}

func moderationVariables(l *ContentModerationLog, cfg *ContentModerationConfig, locale, mask string) map[string]string {
	lang := moderationLocale(locale)
	at := l.CreatedAt
	if at.IsZero() {
		at = time.Now()
	}
	name, model, group := strings.TrimSpace(l.APIKeyName), strings.TrimSpace(l.Model), strings.TrimSpace(l.GroupName)
	key := name
	if key == "" {
		key = mask
	} else if mask != "" {
		key += " (" + mask + ")"
	}
	display := model
	if display == "" {
		display = group
	} else if group != "" {
		display += " · " + group
	}
	category := cmp.Or(strings.TrimSpace(l.HighestCategory), "-")
	labels := map[string]string{
		"harassment":             lang.text("骚扰", "Harassment"),
		"harassment/threatening": lang.text("威胁性骚扰", "Threatening harassment"),
		"hate":                   lang.text("仇恨言论", "Hate speech"),
		"hate/threatening":       lang.text("威胁性仇恨言论", "Threatening hate speech"),
		"illicit":                lang.text("违法活动", "Illicit activity"),
		"illicit/violent":        lang.text("暴力违法活动", "Violent illicit activity"),
		"self-harm":              lang.text("自伤", "Self-harm"),
		"self-harm/intent":       lang.text("自伤意图", "Self-harm intent"),
		"self-harm/instructions": lang.text("自伤指导", "Self-harm instructions"),
		"sexual":                 lang.text("色情内容", "Sexual content"),
		"sexual/minors":          lang.text("涉及未成年人的色情内容", "Sexual content involving minors"),
		"violence":               lang.text("暴力内容", "Violence"),
		"violence/graphic":       lang.text("血腥暴力", "Graphic violence"),
		"keyword":                lang.text("敏感词", "Restricted keyword"),
		"cyber_policy":           lang.text("网络安全风险", "Cybersecurity risk"),
		"content_policy":         lang.text("上游内容策略", "Provider content policy"),
	}
	mode := "observe"
	if l.Mode == ContentModerationModeRiskControlLogOnly || l.Mode == ContentModerationModeCyberLogOnly {
		mode = "log_only"
	} else if l.Action != ContentModerationActionAllow && l.Action != "" {
		mode = "block"
	}
	v := map[string]string{
		"triggered_at":        at.UTC().Format(time.RFC3339),
		"triggered_at_cst":    at.In(time.FixedZone("UTC+8", 8*3600)).Format(time.DateTime),
		"api_key_name":        name,
		"api_key_masked":      mask,
		"api_key_display":     cmp.Or(key, "—"),
		"model":               model,
		"group_name":          cmp.Or(group, "-"),
		"model_group_display": cmp.Or(display, "—"),
		"moderation_category": category,
		"category_label":      cmp.Or(labels[category], category),
		"moderation_score":    fmt.Sprintf("%.3f", l.HighestScore),
		"violation_count":     fmt.Sprint(l.ViolationCount),
		"ban_threshold":       fmt.Sprint(cfg.BanThreshold),
		"upstream_message":    "-",
		"trigger_reason":      lang.reason(l),
		"action_mode":         mode,
		"notice_badge":        lang.text("仅审计", "Audit only"),
		"notice_headline":     lang.text("请求触发内容安全审核", "Request flagged for review"),
		"notice_lead":         lang.text("本次请求已记录，未中断当前调用。", "The request was logged without interrupting the call."),
	}
	if l.Action == ContentModerationActionCyberPolicy {
		v["upstream_message"] = cmp.Or(l.Error, "-")
	}
	if mode == "block" {
		v["notice_badge"] = lang.text("已拦截", "Blocked")
		v["notice_headline"] = lang.text("请求未通过内容安全审核", "Request blocked by content moderation")
		v["notice_lead"] = lang.text("本次请求已拦截，当前 API Key 与账号仍可正常使用。", "This request was blocked. Your API key and account remain available.")
		if l.mailStatus.AccountDisabled {
			v["notice_lead"] = lang.text("本次请求已拦截，账号已处于停用状态。", "This request was blocked. The account was already disabled.")
		} else if !l.mailStatus.KeyActive {
			v["notice_lead"] = lang.text("本次请求已拦截。", "This request was blocked.")
		}
	}
	return v
}

func moderationTemplates(event string) map[string]notificationEmailOfficialTemplate {
	result := map[string]notificationEmailOfficialTemplate{}
	for _, locale := range notificationEmailLocales {
		tr := moderationLocale(locale).text
		badge, title, lead := "{{notice_badge}}", "{{notice_headline}}", "{{notice_lead}}"
		action := tr("请检查请求内容和调用来源。", "Review the request and its source.")
		reason := tr("当前记录", "Current record")
		switch event {
		case NotificationEmailEventContentModerationAPIKeyDisabled:
			badge, title = tr("已停用", "Disabled"), tr("API Key 已停用", "API key disabled")
			lead = tr("此 Key 已停止调用，其他 Key 不受本次停用影响。", "Only this API key was disabled.")
		case NotificationEmailEventContentModerationDisabled:
			badge, title = tr("已停用", "Disabled"), tr("账号已停用", "Account disabled")
			lead = tr("账号下所有 API Key 均已暂停调用。", "All API keys on this account are suspended.")
		case NotificationEmailEventCyberPolicyNotice:
			badge, title = tr("已拒绝", "Rejected"), tr("上游拒绝了本次请求", "Request rejected by the provider")
			lead = tr("模型服务商判定本次请求涉及网络安全风险。", "The model provider flagged a cybersecurity risk.")
		}
		if event != NotificationEmailEventContentModerationViolation {
			action = tr("如需复核，请向管理员提供账号邮箱和触发时间。", "For review, send your account email and the event time to support.")
			reason = tr("停用原因", "Reason")
		}
		row := func(label, value string) string {
			return `<tr><td style="width:112px;color:#64748b;padding:4px 0;vertical-align:top">` + label + `</td><td style="overflow-wrap:anywhere;word-break:break-all;padding:4px 0">` + value + "</td></tr>"
		}
		facts := row("API Key", "{{api_key_display}}") + row(tr("命中类别", "Category"), "{{category_label}}") + row(tr("模型／分组", "Model / group"), "{{model_group_display}}")
		if event != NotificationEmailEventCyberPolicyNotice {
			facts += row(reason, "{{trigger_reason}}")
		}
		facts += row(tr("北京时间", "Time (UTC+8)"), "{{triggered_at_cst}}")
		footer := tr("此邮件由 {{site_name}} 自动发送，请勿直接回复。", "Sent automatically by {{site_name}}. Please do not reply.")
		result[locale] = notificationEmailOfficialTemplate{Subject: "[{{site_name}}] " + title, HTML: `<!doctype html><html lang="` + locale + `"><head><meta name="viewport" content="width=device-width,initial-scale=1"></head>
<body style="margin:0;background:#f8fafc;padding:32px 16px;color:#334155;font:14px/1.5 system-ui,sans-serif">
<table role="presentation" style="width:100%;max-width:560px;margin:auto;background:white;border:1px solid #e2e8f0;border-radius:12px"><tr><td style="padding:24px">
<strong>{{site_name}}</strong> <span style="float:right;background:#f1f5f9;border-radius:6px;padding:2px 8px;font-size:12px">` + badge + `</span>
<h1 style="font-size:20px;margin:18px 0 4px;color:#0f172a">` + title + `</h1>` + lead + `
<table role="presentation" style="width:100%;table-layout:fixed;margin:14px 0;border-collapse:collapse">` + facts + `</table>` + action + `
</td></tr></table><p style="text-align:center;font-size:12px;color:#64748b">` + footer + `</p></body></html>`}
	}
	return result
}
