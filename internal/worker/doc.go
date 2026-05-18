// Package worker hosts background jobs: subscription expiry sweeps, Marzban
// node health checks, referral reward materialisation, and any other periodic
// or queue-driven work the bot itself should not perform inline.
package worker
