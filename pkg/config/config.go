// Package config loads and validates the service configuration from
// environment variables. All required values are validated at startup;
// missing or malformed values cause an immediate panic.
package config

import (
	"fmt"
	"time"

	"github.com/ilyakaznacheev/cleanenv"
)

const (
	EnvProduction  = "production"
	EnvDevelopment = "development"
)

type Config struct {
	AppEnv   string         `env:"APP_ENV" env-default:"development"`
	Server   ServerConfig   `env-prefix:""`
	Database DatabaseConfig `env-prefix:""`
	Redis    RedisConfig    `env-prefix:""`
	Telegram TelegramConfig `env-prefix:""`
	Marzban  MarzbanConfig  `env-prefix:""`
	Stripe   StripeConfig   `env-prefix:""`
	BTCPay   BTCPayConfig   `env-prefix:""`
	Admin    AdminConfig    `env-prefix:""`
}

type ServerConfig struct {
	Host string `env:"SERVER_HOST" env-default:"0.0.0.0"`
	Port int    `env:"SERVER_PORT" env-default:"8080"`
}

type DatabaseConfig struct {
	DSN         string        `env:"DATABASE_URL" env-required:"true"`
	MaxConns    int32         `env:"DATABASE_MAX_CONNS" env-default:"25"`
	IdleConns   int32         `env:"DATABASE_IDLE_CONNS" env-default:"5"`
	MaxLifetime time.Duration `env:"DATABASE_MAX_LIFETIME" env-default:"5m"`
}

type RedisConfig struct {
	Addr     string `env:"REDIS_ADDR" env-required:"true"`
	Password string `env:"REDIS_PASSWORD" env-default:""`
	DB       int    `env:"REDIS_DB" env-default:"0"`
}

type TelegramConfig struct {
	BotToken    string `env:"TELEGRAM_BOT_TOKEN" env-required:"true"`
	UseWebhook  bool   `env:"TELEGRAM_USE_WEBHOOK" env-default:"false"`
	WebhookURL  string `env:"TELEGRAM_WEBHOOK_URL"`
	WebhookPort int    `env:"TELEGRAM_WEBHOOK_PORT" env-default:"8443"`
}

type MarzbanConfig struct {
	BaseURL  string `env:"MARZBAN_BASE_URL" env-required:"true"`
	Username string `env:"MARZBAN_USERNAME" env-required:"true"`
	Password string `env:"MARZBAN_PASSWORD" env-required:"true"`
}

type StripeConfig struct {
	SecretKey     string `env:"STRIPE_SECRET_KEY" env-required:"true"`
	WebhookSecret string `env:"STRIPE_WEBHOOK_SECRET" env-required:"true"`
}

type BTCPayConfig struct {
	URL     string `env:"BTCPAY_URL" env-required:"true"`
	APIKey  string `env:"BTCPAY_API_KEY" env-required:"true"`
	StoreID string `env:"BTCPAY_STORE_ID" env-required:"true"`
}

// AdminConfig sits on the cmd/admin entrypoint. Two things live here that
// don't fit the existing buckets:
//   - Port: the public HTTP edge for webhooks (and future /admin/* routes).
//   - BotUsername: the bot's Telegram handle, needed at config-load time to
//     build the Stripe/BTCPay return URLs. The bot binary reads this from
//     the live Telegram API (c.Bot().Me.Username) at runtime; this env var
//     is a second source of truth that operators must keep in sync if the
//     bot is renamed in BotFather (see AGENTS.md Step 6 block).
//   - BTCPayWebhookSecret: a separate secret from the BTCPay API key, used
//     for HMAC verification of incoming webhooks. BTCPay generates this when
//     you register the webhook in the store dashboard; it's not the same as
//     BTCPAY_API_KEY (which signs outbound API calls).
type AdminConfig struct {
	Port                int    `env:"ADMIN_PORT" env-default:"8080"`
	BotUsername         string `env:"TELEGRAM_BOT_USERNAME" env-required:"true"`
	BTCPayWebhookSecret string `env:"BTCPAY_WEBHOOK_SECRET" env-required:"true"`
	// APIKey is the Bearer token that gates /admin/* routes. Empty means
	// "no admin API available" — RequireAPIKey panics at construction in
	// that case, fail-fast over silently exposing the API. Required because
	// the alternative is operators forgetting to set it and the API ending
	// up publicly reachable.
	APIKey string `env:"ADMIN_API_KEY" env-required:"true"`
}

// MustLoad reads configuration from the environment and panics with a clear
// message if any required variable is missing or invalid.
func MustLoad() *Config {
	var cfg Config
	if err := cleanenv.ReadEnv(&cfg); err != nil {
		panic(fmt.Sprintf("config: failed to load configuration from environment: %v", err))
	}
	// Webhook mode demands a public URL. Telegram won't accept an empty one,
	// and failing here is friendlier than the first incoming update bouncing
	// off a half-configured webhook listener.
	if cfg.Telegram.UseWebhook && cfg.Telegram.WebhookURL == "" {
		panic("config: TELEGRAM_USE_WEBHOOK=true requires TELEGRAM_WEBHOOK_URL to be set")
	}
	return &cfg
}

// IsProduction reports whether the service is running in production mode.
func (c *Config) IsProduction() bool {
	return c.AppEnv == EnvProduction
}
