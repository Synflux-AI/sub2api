package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	xhtml "golang.org/x/net/html"
)

const (
	emailHTTPTimeout          = 30 * time.Second
	maxHTTPEmailResponseBytes = 1 << 20
	maxHTTPEmailErrorSnippet  = 256
	defaultHTTPEmailPlainText = "Email notification"
)

type httpEmailFrom struct {
	Address string `json:"address"`
	Name    string `json:"name,omitempty"`
}

type httpEmailSendRequest struct {
	To      string        `json:"to"`
	From    httpEmailFrom `json:"from"`
	Subject string        `json:"subject"`
	Text    string        `json:"text"`
	HTML    string        `json:"html"`
}

type httpEmailErrorItem struct {
	Code    any    `json:"code"`
	Message string `json:"message"`
}

type httpEmailSendResult struct {
	PermanentBounces []json.RawMessage `json:"permanent_bounces"`
}

type httpEmailSendResponse struct {
	Success bool                 `json:"success"`
	Errors  []httpEmailErrorItem `json:"errors"`
	Result  *httpEmailSendResult `json:"result"`
}

func validateHTTPEmailConfig(config *SMTPConfig, requireFrom bool) (baseURL, accountID, token string, fromAddr *mail.Address, err error) {
	if config == nil {
		return "", "", "", nil, errors.New("missing HTTP email configuration")
	}

	if strings.ContainsAny(config.HTTPBaseURL, "\r\n") {
		return "", "", "", nil, errors.New("invalid email HTTP base URL: contains a line break")
	}
	baseURL = strings.TrimSpace(config.HTTPBaseURL)
	if baseURL == "" {
		return "", "", "", nil, errors.New("email HTTP base URL is required")
	}
	parsedURL, parseErr := url.Parse(baseURL)
	if parseErr != nil {
		return "", "", "", nil, fmt.Errorf("invalid email HTTP base URL: %w", parseErr)
	}
	scheme := strings.ToLower(parsedURL.Scheme)
	if (scheme != "http" && scheme != "https") || parsedURL.Host == "" || parsedURL.Hostname() == "" {
		return "", "", "", nil, errors.New("invalid email HTTP base URL: must be an http or https URL with host")
	}
	if parsedURL.RawQuery != "" || parsedURL.Fragment != "" {
		return "", "", "", nil, errors.New("invalid email HTTP base URL: query and fragment are not allowed")
	}

	if strings.ContainsAny(config.HTTPAccountID, "\r\n") {
		return "", "", "", nil, errors.New("invalid email HTTP account ID: contains a line break")
	}
	accountID = strings.TrimSpace(config.HTTPAccountID)
	if accountID == "" {
		return "", "", "", nil, errors.New("email HTTP account ID is required")
	}

	if strings.ContainsAny(config.HTTPToken, "\r\n") {
		return "", "", "", nil, errors.New("invalid email HTTP token: contains a line break")
	}
	token = strings.TrimSpace(config.HTTPToken)
	if token == "" {
		return "", "", "", nil, errors.New("email HTTP token is required")
	}

	if requireFrom || strings.TrimSpace(config.From) != "" || strings.ContainsAny(config.From, "\r\n") {
		fromAddr, err = parseHTTPEmailAddress(config.From, "from")
		if err != nil {
			return "", "", "", nil, err
		}
	}

	return baseURL, accountID, token, fromAddr, nil
}

func parseHTTPEmailAddress(value, field string) (*mail.Address, error) {
	if strings.ContainsAny(value, "\r\n") {
		return nil, fmt.Errorf("invalid email %s address: contains a line break", field)
	}
	cleaned := strings.TrimSpace(value)
	if cleaned == "" {
		return nil, fmt.Errorf("invalid email %s address: address is empty", field)
	}
	addr, err := mail.ParseAddress(cleaned)
	if err != nil || strings.TrimSpace(addr.Address) == "" || !strings.Contains(addr.Address, "@") {
		if err == nil {
			err = errors.New("address is invalid")
		}
		return nil, fmt.Errorf("invalid email %s address: %w", field, err)
	}
	return addr, nil
}

func (s *EmailService) testHTTPEmailConfig(config *SMTPConfig) error {
	_, _, _, _, err := validateHTTPEmailConfig(config, false)
	return err
}

func (s *EmailService) sendEmailViaHTTP(parent context.Context, config *SMTPConfig, to, subject string, body emailBody) error {
	baseURL, accountID, token, fromAddr, err := validateHTTPEmailConfig(config, true)
	if err != nil {
		return err
	}

	recipientAddr, err := parseHTTPEmailAddress(to, "recipient")
	if err != nil {
		return err
	}

	fromName := strings.TrimSpace(sanitizeEmailHeader(config.FromName))
	if fromName == "" {
		fromName = strings.TrimSpace(sanitizeEmailHeader(fromAddr.Name))
	}

	cleanSubject := sanitizeEmailHeader(subject)
	plainText := body.Text
	if plainText == "" {
		plainText = htmlToPlainText(body.HTML, cleanSubject)
	}

	payload := httpEmailSendRequest{
		To: recipientAddr.Address,
		From: httpEmailFrom{
			Address: fromAddr.Address,
			Name:    fromName,
		},
		Subject: cleanSubject,
		Text:    plainText,
		HTML:    body.HTML,
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal http email payload: %w", err)
	}

	endpointURL := strings.TrimRight(baseURL, "/") + "/accounts/" + url.PathEscape(accountID) + "/email/sending/send"
	ctx, cancel := context.WithTimeout(parent, emailHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(payloadBytes))
	if err != nil {
		return fmt.Errorf("build http email request: %s", sanitizeHTTPEmailSecret(err.Error(), token))
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	//nolint:gosec // G704: 仅向管理员显式配置的发信网关 BaseURL（已校验 http/https scheme 与 host）发起请求
	resp, err := s.getHTTPClient().Do(req)
	if err != nil {
		return fmt.Errorf("send http email: %s", sanitizeHTTPEmailSecret(err.Error(), token))
	}
	defer func() { _ = resp.Body.Close() }()

	rawResp, readErr := io.ReadAll(io.LimitReader(resp.Body, maxHTTPEmailResponseBytes))
	if readErr != nil {
		return fmt.Errorf("read http email response (status %d): %s", resp.StatusCode, sanitizeHTTPEmailSecret(readErr.Error(), token))
	}

	var parsed httpEmailSendResponse
	unmarshalErr := json.Unmarshal(rawResp, &parsed)

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		if unmarshalErr == nil {
			if errDetail := formatHTTPEmailErrors(parsed.Errors, token); errDetail != "" {
				return fmt.Errorf("http email gateway returned status %d: %s", resp.StatusCode, errDetail)
			}
		}
		if snippet := sanitizeHTTPEmailBodySnippet(rawResp, token); snippet != "" {
			return fmt.Errorf("http email gateway returned status %d: %s", resp.StatusCode, snippet)
		}
		return fmt.Errorf("http email gateway returned status %d", resp.StatusCode)
	}

	if unmarshalErr != nil {
		return fmt.Errorf("decode http email response (status %d): %s", resp.StatusCode, sanitizeHTTPEmailSecret(unmarshalErr.Error(), token))
	}
	if !parsed.Success {
		if errDetail := formatHTTPEmailErrors(parsed.Errors, token); errDetail != "" {
			return fmt.Errorf("http email gateway rejected request: %s", errDetail)
		}
		return errors.New("http email gateway rejected request (success=false)")
	}
	if parsed.Result != nil && len(parsed.Result.PermanentBounces) > 0 {
		return fmt.Errorf("http email gateway reported %d permanent bounce(s)", len(parsed.Result.PermanentBounces))
	}

	return nil
}

func formatHTTPEmailErrors(errs []httpEmailErrorItem, token string) string {
	if len(errs) == 0 {
		return ""
	}
	parts := make([]string, 0, len(errs))
	for _, item := range errs {
		msg := strings.TrimSpace(sanitizeHTTPEmailSecret(item.Message, token))
		code := ""
		if item.Code != nil {
			code = strings.TrimSpace(sanitizeHTTPEmailSecret(fmt.Sprint(item.Code), token))
		}
		switch {
		case code != "" && msg != "":
			parts = append(parts, fmt.Sprintf("%s: %s", code, msg))
		case msg != "":
			parts = append(parts, msg)
		case code != "":
			parts = append(parts, code)
		}
	}
	return strings.Join(parts, "; ")
}

func sanitizeHTTPEmailBodySnippet(raw []byte, token string) string {
	cleaned := sanitizeHTTPEmailSecret(strings.Join(strings.Fields(string(raw)), " "), token)
	if len(cleaned) > maxHTTPEmailErrorSnippet {
		return cleaned[:maxHTTPEmailErrorSnippet] + "..."
	}
	return cleaned
}

func sanitizeHTTPEmailSecret(msg, token string) string {
	if token == "" {
		return msg
	}
	sanitized := strings.ReplaceAll(msg, token, "[REDACTED]")
	if escaped := url.QueryEscape(token); escaped != "" && escaped != token {
		sanitized = strings.ReplaceAll(sanitized, escaped, "[REDACTED]")
	}
	return sanitized
}

func isSkippedHTMLTextTag(tag string) bool {
	switch tag {
	case "style", "script", "head", "title":
		return true
	default:
		return false
	}
}

func isPlainTextBlockTag(tag string) bool {
	switch tag {
	case "br", "hr", "p", "div", "li", "tr", "h1", "h2", "h3", "h4", "h5", "h6",
		"section", "article", "header", "footer", "blockquote", "pre", "table":
		return true
	default:
		return false
	}
}

// htmlToPlainText extracts readable plain text from an HTML email body so HTTP
// REST requests always carry a clean non-empty text fallback alongside html.
func htmlToPlainText(body, fallbackSubject string) string {
	tokenizer := xhtml.NewTokenizer(strings.NewReader(body))
	var buf strings.Builder
	skipDepth := 0

	for {
		tt := tokenizer.Next()
		if tt == xhtml.ErrorToken {
			break
		}

		switch tt {
		case xhtml.StartTagToken:
			tagBytes, _ := tokenizer.TagName()
			tag := strings.ToLower(string(tagBytes))
			if isSkippedHTMLTextTag(tag) {
				skipDepth++
				continue
			}
			if skipDepth == 0 && isPlainTextBlockTag(tag) {
				_ = buf.WriteByte('\n')
			}
		case xhtml.SelfClosingTagToken:
			tagBytes, _ := tokenizer.TagName()
			tag := strings.ToLower(string(tagBytes))
			if skipDepth == 0 && isPlainTextBlockTag(tag) {
				_ = buf.WriteByte('\n')
			}
		case xhtml.EndTagToken:
			tagBytes, _ := tokenizer.TagName()
			tag := strings.ToLower(string(tagBytes))
			if isSkippedHTMLTextTag(tag) {
				if skipDepth > 0 {
					skipDepth--
				}
				continue
			}
			if skipDepth == 0 && isPlainTextBlockTag(tag) {
				_ = buf.WriteByte('\n')
			}
		case xhtml.TextToken:
			if skipDepth == 0 {
				_, _ = buf.Write(tokenizer.Text())
			}
		}
	}

	rawLines := strings.Split(buf.String(), "\n")
	lines := make([]string, 0, len(rawLines))
	blankPending := false
	for _, rawLine := range rawLines {
		trimmed := strings.Join(strings.Fields(rawLine), " ")
		if trimmed == "" {
			if len(lines) > 0 {
				blankPending = true
			}
			continue
		}
		if blankPending {
			lines = append(lines, "")
			blankPending = false
		}
		lines = append(lines, trimmed)
	}

	plain := strings.TrimSpace(strings.Join(lines, "\n"))
	if plain != "" {
		return plain
	}
	if fallback := strings.TrimSpace(fallbackSubject); fallback != "" {
		return fallback
	}
	return defaultHTTPEmailPlainText
}
