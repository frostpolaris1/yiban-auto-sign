package yiban

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/protocol"
)

// positionTTL 是 signPosition 响应的短缓存。
// 宿主可能先取窗口再取目标；缓存避免同一账号连打两次平台。
const positionTTL = 5 * time.Second

// SignPosition 读取签到任务，按账号缓存 5 秒。
func (c *Client) SignPosition(ctx context.Context, accountID string, cred contract.Credential) (protocol.SignPositionConfig, error) {
	c.posMu.Lock()
	if entry, ok := c.positions[accountID]; ok && c.clock.Now().Sub(entry.at) < positionTTL {
		cfg := entry.cfg
		c.posMu.Unlock()
		return cfg, nil
	}
	c.posMu.Unlock()

	var cfg protocol.SignPositionConfig
	err := c.withSession(ctx, accountID, cred, func(ctx context.Context, client *http.Client, csrf string) error {
		req, err := newRequest(ctx, http.MethodGet,
			withQuery(c.endpoints.SignPosition, url.Values{"CSRF": {csrf}}), nil)
		if err != nil {
			return err
		}
		setAppHeaders(req)
		addCSRF(req, csrf)
		resp, body, err := c.do(client, req)
		if err != nil {
			return err
		}
		// WAF 判定先于状态码：拦截页可能带 4xx，按状态归 transient 只会重发同一请求。
		if wafBlocked(string(body)) {
			return blockedOutcome(string(body))
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return outcome(contract.OutcomeTransient,
				fmt.Sprintf("signPosition status %d", resp.StatusCode))
		}
		envelope, err := protocol.ParseAPIEnvelope(body)
		if err != nil {
			return parseOutcome(err)
		}
		if !protocol.CodeIsOK(envelope.Code) {
			return outcome(contract.OutcomeUnknown,
				fmt.Sprintf("signPosition code %v", envelope.Code))
		}
		data, ok := envelope.Data.(map[string]any)
		if !ok {
			return outcome(contract.OutcomeUnknown, "signPosition data is not an object")
		}
		parsed, err := protocol.ParseSignPosition(data)
		if err != nil {
			return parseOutcome(err)
		}
		cfg = parsed
		c.posMu.Lock()
		c.positions[accountID] = positionEntry{at: c.clock.Now(), cfg: parsed}
		c.posMu.Unlock()
		return nil
	})
	return cfg, err
}

// DeviceState 读回服务端登记的设备。
func (c *Client) DeviceState(ctx context.Context, accountID string, cred contract.Credential) (protocol.DeviceState, error) {
	var state protocol.DeviceState
	err := c.withSession(ctx, accountID, cred, func(ctx context.Context, client *http.Client, csrf string) error {
		req, err := newRequest(ctx, http.MethodGet,
			withQuery(c.endpoints.DeviceState, url.Values{"CSRF": {csrf}}), nil)
		if err != nil {
			return err
		}
		setAppHeaders(req)
		addCSRF(req, csrf)
		resp, body, err := c.do(client, req)
		if err != nil {
			return err
		}
		if wafBlocked(string(body)) {
			return blockedOutcome(string(body))
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return outcome(contract.OutcomeTransient,
				fmt.Sprintf("device status %d", resp.StatusCode))
		}
		envelope, err := protocol.ParseAPIEnvelope(body)
		if err != nil {
			return parseOutcome(err)
		}
		if !protocol.CodeIsOK(envelope.Code) {
			return outcome(contract.OutcomeUnknown,
				fmt.Sprintf("device code %v", envelope.Code))
		}
		parsed, err := protocol.ParseDeviceState(envelope.Data)
		if err != nil {
			return parseOutcome(err)
		}
		state = parsed
		return nil
	})
	return state, err
}

// SubmitSignIn 提交一次签到。
// **不自动重试**：POST 非幂等；999 由调用方按 AttemptID 去重。
func (c *Client) SubmitSignIn(ctx context.Context, accountID string, cred contract.Credential, body string) (protocol.Envelope, error) {
	var envelope protocol.Envelope
	err := c.withSessionNoRetry(ctx, accountID, cred, func(ctx context.Context, client *http.Client, csrf string) error {
		req, err := newRequest(ctx, http.MethodPost,
			withQuery(c.endpoints.SignIn, url.Values{"CSRF": {csrf}}), strings.NewReader(body))
		if err != nil {
			return err
		}
		setAppHeaders(req)
		addCSRF(req, csrf)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		var wroteRequest atomic.Bool
		trace := &httptrace.ClientTrace{
			// 只有请求体完整写出后才能断言「平台可能已受理」：
			// 写头之后、写体中途失败仍按未发出处理，不标记未确认。
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				if info.Err == nil {
					wroteRequest.Store(true)
				}
			},
		}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
		resp, data, err := c.do(client, req)
		if err != nil {
			if wroteRequest.Load() {
				return errors.Join(contract.ErrSubmitUnconfirmed, err)
			}
			return err
		}
		if wafBlocked(string(data)) {
			return blockedOutcome(string(data))
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return errors.Join(contract.ErrSubmitUnconfirmed,
				fmt.Errorf("signIn status %d", resp.StatusCode))
		}
		parsed, err := protocol.ParseAPIEnvelope(data)
		if err != nil {
			// 请求体已完整写出：解析失败说明拿不到明确结果。
			// 信封 code=999（会话失效）同样按未确认处理：非幂等 POST 的
			// 999 无法证明平台是否已受理（withSessionNoRetry 不自动重发正因
			// 如此），存疑时交给宿主发现对账，而不是作为明确 transient 结论
			// 清除未确认标记后自动换新 AttemptID 重发。
			var expired *protocol.SessionExpired
			if errors.As(err, &expired) {
				return errors.Join(contract.ErrSubmitUnconfirmed, err)
			}
			return errors.Join(contract.ErrSubmitUnconfirmed, parseOutcome(err))
		}
		envelope = parsed
		return nil
	})
	c.clearPositions(accountID)
	return envelope, err
}
