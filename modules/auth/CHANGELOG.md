# Changelog — auth

All notable changes to this module are documented here. Format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versions
follow [SemVer](https://semver.org/) within the rules described in the
top-level [VERSIONING.md](../../VERSIONING.md).

## [Unreleased]

## [v0.3.2] — 2026-12-19

### Fixed

- `adapter/google`: `(*Provider).AuthorizeURL` no longer hardcodes
  `access_type=offline` and `prompt=consent`, which forced Google to re-prompt
  for consent (and sometimes re-authenticate) on every login even though
  `Exchange` does not use a refresh token. It now defaults to
  `prompt=select_account` unless `prompt` is explicitly provided via `extra`.

## [v0.3.0] — 2026-11-18

### Breaking

- Access tokens carry `token_type`; tokens issued by earlier versions are
  rejected and users sign in again. `jwt.Config.Revocations` lets logout revoke
  the submitted token.
- `OAuthService.StartOAuth`, `OAuthCallback`, `ExchangeToken` and
  `port.ExchangeCodeStore.Consume` take the browser challenge/verifier binding
  described under Security.

### Added

- `google.Config.HTTPClient` / `github.Config.HTTPClient`: inject an
  instrumented client; `HTTPTimeout` still applies.

### Security

- OAuth state is now bound to the initiating browser with an HttpOnly flow
  cookie and an atomically consumed shared-store record. Callback exchange
  codes are additionally bound to a per-tab verifier, preventing login CSRF
  and session swapping when callback URLs are copied to another browser.
- Google and GitHub state JWTs now carry a fresh random `jti`, and abandoned
  OAuth flow/exchange rows are cleaned opportunistically.

## [v0.1.1] — 2025

### Fixed

- `adapter/emailcode` no longer panics when the mailer fails in debug
  mode — surfaces the underlying email error instead.

## [v0.1.0] — 2025

### Added

- Initial release. Email-code passwordless flow + Google OAuth
  (`adapter/google`) + JWT session/WS-ticket signers (`adapter/jwt`) +
  in-memory rate-limit + exchange-code stores (`adapter/memstore`) +
  in-process event bus (`adapter/eventbus`).
- DDD layout: `domain/` (Identity, Token, OAuthProfile, errors),
  `event/` (UserSignedUp, UserLoggedIn), `port/` (`UserStore`,
  `RoleResolver`, `IdentityProvider`, `TokenSigner`, `WSTicketSigner`,
  `EmailCodeIssuer`/`Verifier`, `ExchangeCodeStore`, `EventBus`),
  `app/` use cases, `http/` Gin handlers + `RequireUser` middleware.
