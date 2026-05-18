-- Reverse of 001_initial_schema.up.sql.
-- Drops are issued in dependency order (children before parents).

DROP INDEX IF EXISTS idx_vpn_accounts_user_id;
DROP TABLE IF EXISTS vpn_accounts;

DROP TABLE IF EXISTS vpn_nodes;

DROP INDEX IF EXISTS idx_referral_rewards_user_id;
DROP TABLE IF EXISTS referral_rewards;

DROP INDEX IF EXISTS idx_referrals_referee_user_id;
DROP INDEX IF EXISTS idx_referrals_referrer_user_id;
DROP TABLE IF EXISTS referrals;

DROP INDEX IF EXISTS idx_promo_codes_code;
DROP TABLE IF EXISTS promo_codes;

DROP INDEX IF EXISTS idx_subscriptions_status;
DROP INDEX IF EXISTS idx_subscriptions_user_id;
DROP TABLE IF EXISTS subscriptions;

DROP INDEX IF EXISTS idx_users_telegram_id;
DROP TABLE IF EXISTS users;
