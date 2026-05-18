// Package bot test helpers: fakeContext.
//
// We hand-roll a telebot.Context double rather than reach for a mocking
// library. Why a hand-roll?
//   - We only need the half-dozen methods the bot actually invokes
//     (Sender, Message, Callback, Send, Reply, Respond, Get, Set, Text,
//     Bot). Stubbing more is just dead code.
//   - Embedding the telebot.Context interface as a nil field makes any
//     un-stubbed method nil-panic — which matches the project's "panic on
//     unset mock" convention for high-consequence side-effects (the same
//     policy TransportClientMock uses). A test that hits an unanticipated
//     telebot method fails loudly with the method name in the trace,
//     instead of returning a silent zero value.
//
// The fake records every Send/Reply/Respond call so handler tests can
// assert on what was sent. For HandleReferral, which reads c.Bot().Me.Username,
// the fake hands back a *telebot.Bot constructed in Offline mode whose Me
// is set manually — no network, no token, no Telegram API touched.
package bot

import (
	"sync"

	telebot "gopkg.in/telebot.v3"
)

// sendCall captures one Send/Reply invocation: the `what` payload and the
// option list (parse mode, reply markup, etc.).
type sendCall struct {
	What any
	Opts []any
}

// fakeContext is a recording telebot.Context double. The embedded
// telebot.Context is intentionally nil — calling a method we haven't
// overridden produces a nil dereference panic naming the method, which is
// exactly the loud failure we want.
type fakeContext struct {
	telebot.Context

	sender   *telebot.User
	chat     *telebot.Chat
	message  *telebot.Message
	callback *telebot.Callback
	text     string
	bot      *telebot.Bot

	mu        sync.Mutex
	sent      []sendCall
	replied   []sendCall
	responded []*telebot.CallbackResponse
	store     map[string]any
}

func newFakeContext() *fakeContext {
	return &fakeContext{store: map[string]any{}}
}

func (c *fakeContext) Sender() *telebot.User    { return c.sender }
func (c *fakeContext) Chat() *telebot.Chat      { return c.chat }
func (c *fakeContext) Message() *telebot.Message { return c.message }
func (c *fakeContext) Callback() *telebot.Callback {
	if c.callback != nil {
		return c.callback
	}
	return nil
}
func (c *fakeContext) Text() string  { return c.text }
func (c *fakeContext) Bot() *telebot.Bot { return c.bot }

func (c *fakeContext) Send(what any, opts ...any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, sendCall{What: what, Opts: opts})
	return nil
}

func (c *fakeContext) Reply(what any, opts ...any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replied = append(c.replied, sendCall{What: what, Opts: opts})
	return nil
}

func (c *fakeContext) Respond(resp ...*telebot.CallbackResponse) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(resp) == 0 {
		c.responded = append(c.responded, nil)
	} else {
		c.responded = append(c.responded, resp...)
	}
	return nil
}

func (c *fakeContext) Set(key string, val any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store[key] = val
}

func (c *fakeContext) Get(key string) any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.store[key]
}

// sentTexts collects the string payload from each Send call. Non-string
// payloads (markups passed via the opts slot) are filtered out.
func (c *fakeContext) sentTexts() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.sent))
	for _, s := range c.sent {
		if str, ok := s.What.(string); ok {
			out = append(out, str)
		}
	}
	return out
}

// hasSent reports whether any Send call carried a string equal to `text`.
func (c *fakeContext) hasSent(text string) bool {
	for _, t := range c.sentTexts() {
		if t == text {
			return true
		}
	}
	return false
}

// sentAny reports whether any string payload contains the given substring.
func (c *fakeContext) sentAny(substr string) bool {
	for _, t := range c.sentTexts() {
		if substr == "" || containsString(t, substr) {
			return true
		}
	}
	return false
}

// sentOptsHas reports whether any Send opt of any call has the supplied
// reply-markup pointer. Used to confirm a specific menu (MainMenu, BuyMenu,
// etc.) was attached to a particular Send call.
func (c *fakeContext) sentOptsHas(markup *telebot.ReplyMarkup) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.sent {
		for _, o := range s.Opts {
			if m, ok := o.(*telebot.ReplyMarkup); ok && m == markup {
				return true
			}
		}
	}
	return false
}

// offlineBot builds a *telebot.Bot in Offline mode (no Telegram API call).
// Tests that need c.Bot().Me.Username set it explicitly after construction.
// Returns nil on error — callers should t.Fatalf so the test stops cleanly.
func offlineBot(username string) (*telebot.Bot, error) {
	b, err := telebot.NewBot(telebot.Settings{Offline: true, Token: "test-token"})
	if err != nil {
		return nil, err
	}
	b.Me = &telebot.User{Username: username, IsBot: true}
	return b, nil
}

// containsString is strings.Contains spelled out to avoid pulling in the
// import here and keep the file dependency-light.
func containsString(s, substr string) bool {
	if substr == "" {
		return true
	}
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
