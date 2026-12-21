package service

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"strings"
)

func (s *UserService) RenderConfirmationPage(ctx context.Context, language, nonce string) string {
	locale := "zh"
	if strings.TrimSpace(language) != "" {
		locale = normalizeNotificationLocale(language)
	}
	var repo SettingRepository
	if s != nil {
		repo = s.settingRepo
	}
	templates := NewNotificationEmailService(repo, nil)
	// A settings outage must not stop a recipient from using an existing link.
	page, _ := templates.ConfirmationTemplate(ctx, locale)
	return templates.renderConfirmation(ctx, locale, page, "confirm", nonce)
}

func (s *NotificationEmailService) PreviewConfirmation(ctx context.Context, locale string, page ConfirmationTemplate, state string) string {
	return s.renderConfirmation(ctx, locale, page, state, "")
}

func (s *NotificationEmailService) renderConfirmation(ctx context.Context, locale string, page ConfirmationTemplate, state, nonce string) string {
	brand := loadNotificationEmailBrand(ctx, s.settingRepo)
	name := html.EscapeString(brand.Name)
	header := name
	if brand.Wordmark != "" {
		header = fmt.Sprintf(`<img class="wordmark" alt="%s" src="%s">`, name, html.EscapeString(brand.Wordmark))
	} else if brand.Logo != "" {
		header = fmt.Sprintf(`<img width="28" height="28" alt="" src="%s">%s`, html.EscapeString(brand.Logo), name)
	}
	color := brand.Color
	if color == "" {
		color = "#0f766e"
	}

	item := page[state]
	progress, noScript := "正在确认…", "请启用 JavaScript 后重新打开邮件链接。"
	if locale == "en" {
		progress, noScript = "Confirming…", "Enable JavaScript and reopen the link in your email."
	}
	hidden := " hidden"
	if nonce == "" && item.Button != "" {
		hidden = ""
	}
	content := fmt.Sprintf(confirmationPage, nonce, header, name, color, html.EscapeString(locale), html.EscapeString(item.Title), html.EscapeString(item.Layout+" "+item.Style), html.EscapeString(state), html.EscapeString(item.Body), hidden, html.EscapeString(item.Button), html.EscapeString(item.Hint))
	if nonce == "" {
		return content + "</body></html>"
	}
	// encoding/json escapes HTML delimiters in script data. Only fixed JS runs.
	data, _ := json.Marshal(page)
	return content + fmt.Sprintf(confirmationScript, noScript, nonce, data, progress)
}

const confirmationPage = `<!doctype html>
<html lang="%[5]s"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>%[6]s · %[3]s</title>
<style nonce="%[1]s">
:root{--accent:%[4]s}
body{margin:0;padding:32px 16px;background:#f8fafc;color:#334155;font:15px/1.7 system-ui,"PingFang SC","Microsoft YaHei",sans-serif}
main{max-width:560px;margin:clamp(0px,12vh,120px) auto;overflow-wrap:anywhere}
header{display:flex;align-items:center;gap:8px;margin:0 4px 16px;font-size:20px;font-weight:650;color:#1e293b}
img{object-fit:contain}.wordmark{width:auto;height:28px;max-width:min(148px,100%%);object-position:left}
section{padding:clamp(20px,5vw,24px);background:white;border:1px solid #e2e8f0;border-radius:12px}
h1{font-size:22px;line-height:1.4;margin:0 0 12px}
h1,p,footer{white-space:pre-line}button{max-width:100%%;overflow-wrap:anywhere}
.center{text-align:center}.center header{justify-content:center}.plain{background:white}.plain section{padding:18px 4px;border:0}.plain header{margin-bottom:0}
p{color:#475569;margin:0;text-wrap:pretty}
button{margin-top:20px;padding:9px 22px;background:var(--accent);color:white;border:0;border-radius:8px;font:inherit;font-size:14px;font-weight:600;cursor:pointer}
button:enabled:hover{filter:brightness(.9)}button:enabled:active{filter:brightness(.8)}
button:focus-visible{outline:3px solid var(--accent);outline-offset:3px}button:disabled{opacity:.65;cursor:wait}
footer{margin:14px 4px;color:#64748b;font-size:13px;text-wrap:pretty}
.success{color:var(--accent)}.expired{color:#92400e}
@media(max-width:480px){button{width:100%%}main{margin-top:5vh}}
</style></head><body class="%[7]s"><main>
<header>%[2]s</header>
<section><div role="status"><h1 class="%[8]s">%[6]s</h1>
<p>%[9]s</p></div>
<button type="button"%[10]s>%[11]s</button></section>
<footer>%[12]s</footer></main>`

const confirmationScript = `<noscript>%s</noscript>
<script nonce="%s">
const states = %s;
const logo = document.querySelector('header img');
if (logo) {
  const fallback = () => logo.replaceWith(logo.alt);
  logo.addEventListener('error', fallback, {once: true});
  if (logo.complete && !logo.naturalWidth) fallback();
}
const params = new URLSearchParams(location.hash.slice(1));
history.replaceState(null, '', location.pathname);
const request_id = params.get('request_id');
const token = params.get('token');
const button = document.querySelector('button');
const message = document.querySelector('p');
function show(state) {
  const item = states[state];
  const heading = document.querySelector('h1');
  heading.textContent = document.title = item.title;
  heading.className = state;
  document.body.className = item.layout + ' ' + item.style;
  message.textContent = item.body;
  document.querySelector('footer').textContent = item.hint;
  button.hidden = !item.button;
  button.textContent = item.button;
  button.disabled = false;
}
if (!request_id || !token || !/^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i.test(request_id) || !/^[A-Za-z0-9_-]{43}$/.test(token)) {
  show('expired');
} else {
  button.hidden = false;
  button.addEventListener('click', async () => {
    button.disabled = true;
    button.textContent = '%s';
    try {
      const result = await fetch(location.pathname, {
        method: 'POST', credentials: 'omit', redirect: 'error',
        headers: {'Content-Type': 'application/json'}, body: JSON.stringify({request_id, token})
      });
      if (result.status === 400) {
        show('expired');
      } else if (result.ok && (await result.json()).data?.success === true) {
        show('success');
      } else {
        show('retry');
      }
    } catch {
      show('retry');
    }
  });
}
</script></body></html>`
