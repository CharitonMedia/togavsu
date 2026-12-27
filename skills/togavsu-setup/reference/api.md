# Setup API calls: the nine-scope setup token covers every call from Settings on

Every call goes to `https://<address>`, the address the stack was started with, and sends and gets JSON. The health, setup, and sign-in calls take no token. The sign-in cookie issues the setup token, and every later call sends that bearer token. A bearer token works only on routes listed in `api/openapi/v1/mcp-tools.json`; every route below from Settings on is one of them.

## Reaching the install

Pick one way and use it for every call.

- Public certificate: `curl -q https://<address>/...`.
- Local certificate on Linux: `curl -q --cacert ./togavsu-local-root.crt --capath /dev/null https://<address>/...`, with the file copied out as Local certificate in step 5 of SKILL.md says. `--capath /dev/null` makes that file the only authority curl accepts. With `--cacert` alone, curl on Debian, Ubuntu, and similar systems still accepts any certificate the system trusts, so another server with a public certificate for the same name would pass.
- Local certificate on Windows: `curl.exe -q --ssl-revoke-best-effort --cacert .\togavsu-local-root.crt https://<address>/...`, with the same copied file. Windows' curl then accepts only a server certificate from that root, for that address; once `--cacert` is given it doesn't use the system's authorities. `--ssl-revoke-best-effort` is needed because Caddy's local certificates name no revocation list; it turns off no other check.
- A public domain whose DNS doesn't point here yet: add `--resolve <address>:443:127.0.0.1` so the call reaches this computer.

Never turn certificate checks off: no `-k`, no `--insecure`, no `-SkipCertificateCheck`, not even for this install. The first admin's password, the backup passphrase, and the setup token all go over these calls. If a call fails on the certificate, stop and find out why. Always put `-q` first: it makes curl skip any curl config file (`.curlrc`, or `_curlrc` on Windows), where a saved `insecure` would otherwise turn the check off despite `--cacert`. `-q` works only as the very first argument.

Run the examples with bash; the `A` array below won't parse in `sh`. They use Linux `curl` with these variables. Set `C` to the flags you picked. `--fail-with-body` stops on a failed call and still shows Togavsu's reason (`{"code","message","field","status"}`); plain `-f` hides it. Run every step that needs `$T` in one shell or one script, as the rules in SKILL.md say.

```bash
BASE=https://<address>
C="-q --fail-with-body -sS --cacert ./togavsu-local-root.crt --capath /dev/null"   # keep -q first; drop --cacert and --capath for a public certificate
```

In PowerShell on a local certificate, use `curl.exe` with `--ssl-revoke-best-effort --cacert .\togavsu-local-root.crt` in place of `--cacert` and `--capath`, still with `-q` first. Do that even after the trust script has run: Windows' own list also holds every public authority, so anything that checks against it would accept another server with a public certificate for the same name. On a public certificate, `curl.exe` with the same arguments works, and so does `Invoke-RestMethod -Method <M> -Uri $BASE/... -Headers @{Authorization="Bearer $T"} -ContentType application/json -Body (ConvertTo-Json -Compress $obj)`. Build JSON bodies with `jq -n` or `ConvertTo-Json`, never by pasting a secret into a string by hand.

## Health and setup state

```bash
curl $C $BASE/api/v1/health          # {"status":"ok","version":"...","demo":false}
curl $C $BASE/api/v1/setup           # {"ready":false,"setup_code_required":true} before setup
```

## Route B: first-run setup through the API

The code comes from `docker compose exec -T core /usr/local/bin/core setup-code`, which makes a new code and prints `TOGAVSU SETUP CODE: XXXX-XXXX-XXXX`.

```bash
CODE=$(docker compose exec -T core /usr/local/bin/core setup-code | sed -n 's/^TOGAVSU SETUP CODE: //p' | tr -d '\r')   # never echo it
[ -n "$CODE" ] || { echo 'no setup code'; exit 1; }
# ADMIN_PW and PASSPHRASE hold what the person told you. Never echo them.
jq -n --arg code "$CODE" --arg firm "<firm name>" --arg tz "<time zone>" \
      --arg name "<admin name>" --arg email "<admin email>" \
      --arg pw "$ADMIN_PW" --arg pp "$PASSPHRASE" \
  '{setup_code:$code, firm_name:$firm, time_zone:$tz, admin_name:$name, admin_email:$email, password:$pw, backup_passphrase:$pp}' \
| { SETUP=$(curl $C -X POST $BASE/api/v1/setup -H 'Content-Type: application/json' --data-binary @-) \
    || { echo "setup failed: $(printf %s "$SETUP" | jq -r '.code // "no answer"')"; exit 1; }; } || exit 1
echo setup done
```

The answer holds the admin's two-factor secret. Never print it. The block prints only `setup done` or Togavsu's error code; the answer lives only inside the braces, which run in a subshell. A failure stops the script before the sign-in below. A `201` with `"status":"totp_enrollment_required"` means setup is done and two-factor is offered; leave two-factor for the person.

On a failure the block prints Togavsu's code:

- `setup_code_invalid`: the code changed. Run `setup-code` once more and retry once. If it fails again, stop and tell the person.
- `already_set_up`: someone has finished setup.

Sign in and issue the setup token. The session lives in a scratch cookie jar; the block deletes it.

```bash
JAR=$(mktemp)
LOGIN=$(jq -n --arg e "<admin email>" --arg p "$ADMIN_PW" '{email:$e,password:$p}' \
  | curl $C -c "$JAR" -X POST $BASE/api/v1/auth/login -H 'Content-Type: application/json' --data-binary @-)
[ "$(printf %s "$LOGIN" | jq -r .status)" = authenticated ] || { echo "login status: $(printf %s "$LOGIN" | jq -r '.status // .code')"; rm -f "$JAR"; exit 1; }
CSRF=$(printf %s "$LOGIN" | jq -r .csrf_token)
TOK=$(curl $C -b "$JAR" -X POST $BASE/api/v1/api-tokens -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d '{"name":"togavsu-setup","scopes":["settings:read","settings:write","modules:read","modules:write","ai:admin","backups:admin","tokens:read","tokens:write","updates:admin"]}')
T=$(printf %s "$TOK" | jq -r '.secret // empty'); TOKEN_ID=$(printf %s "$TOK" | jq -r '.token.id // empty')
[ -n "$T" ] && [ -n "$TOKEN_ID" ] || { echo "token not issued: $(printf %s "$TOK" | jq -r '.code // "no answer"')"; rm -f "$JAR"; exit 1; }
rm -f "$JAR"; unset ADMIN_PW PASSPHRASE CODE TOK CSRF LOGIN
```

Login answers `status: authenticated` when signed in. Any other status means two-factor stands in the way: `totp_required` when the account has it on, `enrollment_required` when the firm requires it and the account hasn't set it up. Use route A instead.

The token body leaves out `owner_user_id`; the running core then binds the token to the signed-in admin. The OpenAPI document marks `owner_user_id` as required.

From here on every call sends `-H "Authorization: Bearer $T"`. Writes with a bearer token need no CSRF header.

```bash
A=(-H "Authorization: Bearer $T" -H 'Content-Type: application/json')
```

## Settings

```bash
curl $C "${A[@]}" "$BASE/api/v1/settings?tab=<tab>"         # list a tab (notifications_mail, ai, backups, updates): key, value, default, help
curl $C "${A[@]}" $BASE/api/v1/settings/<key>                # one setting
curl $C "${A[@]}" -X PATCH $BASE/api/v1/settings/<key> -d '{"value": <json value>}'
```

Values are typed: strings in quotes, numbers and booleans bare (`{"value":587}`, `{"value":true}`). The core reads the `tab` query; the OpenAPI document doesn't list it.

## Mail

```bash
set_setting() { jq -n --argjson v "$2" '{value:$v}' | curl $C "${A[@]}" -X PATCH "$BASE/api/v1/settings/$1" --data-binary @- > /dev/null; }
set_setting mail.smtp_host     "$(jq -n --arg v '<host>' '$v')"
set_setting mail.smtp_port     <port>
set_setting mail.smtp_username "$(jq -n --arg v '<user>' '$v')"          # leave '' for a no-sign-in relay
set_setting mail.smtp_from     "$(jq -n --arg v '<From address>' '$v')"  # may hold spaces: "Firm <x@y>"
set_setting mail.smtp_starttls true                                       # false only for a no-sign-in relay
set_setting mail.smtp_security '"auto"'                                   # implicit TLS on 465, STARTTLS elsewhere; or "starttls" / "implicit_tls"
jq -n --arg p "$SMTP_PW" '{password:$p}' | curl $C "${A[@]}" -X PUT $BASE/api/v1/mail/smtp-password --data-binary @-   # 204
unset SMTP_PW
curl $C "${A[@]}" -X POST $BASE/api/v1/mail/test -d '{"to":"<test recipient>"}'   # 202 {"accepted":true}; 400 says why
```

A 400 reading "the test message was not sent: unencrypted connection" means a user name is set and the server didn't offer STARTTLS; Togavsu won't send a password unencrypted. "the server does not offer STARTTLS" means `mail.smtp_starttls` is on and the server can't encrypt. "couldn't start implicit TLS" means `mail.smtp_security` picked implicit TLS (port 465 on `auto`) and the server didn't answer in TLS or its certificate isn't trusted.

## AI provider

```bash
jq -n --arg k "$AI_KEY" '{api_key:$k}' \
  | curl $C "${A[@]}" -X PUT $BASE/api/v1/ai/providers/<anthropic|openai>/key --data-binary @-
# openai_compatible also takes base_url:
#   jq -n --arg k "$AI_KEY" --arg u "<https://host/v1>" '{api_key:$k, base_url:$u}'
unset AI_KEY
curl $C "${A[@]}" -X POST $BASE/api/v1/ai/providers/<provider>/check   # {"ok":true} or {"ok":false,"detail":...}
curl $C "${A[@]}" -X PATCH $BASE/api/v1/settings/ai.primary_provider -d '{"value":"<anthropic|openai|compatible>"}'
curl $C "${A[@]}" -X PATCH $BASE/api/v1/settings/ai.primary_strong_model -d '{"value":"<model>"}'
curl $C "${A[@]}" -X PATCH $BASE/api/v1/settings/ai.primary_fast_model -d '{"value":"<model>"}'
```

Hosted providers refuse an empty `api_key`. `local` takes `{"base_url": ...}` with no key, and with `ai.primary_provider` set to `local` that address alone starts Doc Tender.

## Modules

```bash
curl $C "${A[@]}" $BASE/api/v1/trusted-signing-keys          # keys the core trusts for module packages
curl $C -H "Authorization: Bearer $T" -X POST $BASE/api/v1/modules -F "package=@<dir>/<module>.signed.json"
#   202: {"id":..., "status":"awaiting_approval", "permissions":[{"scope","reason","required","approved"}], ...}
curl $C "${A[@]}" $BASE/api/v1/modules                         # data[]: id, name, version, enabled, status, startup, last_error
```

The person decides the permissions in the browser (SKILL.md step 7). The same decision through the API is `POST /api/v1/modules/<id>/permissions` with `{"decisions":[{"scope":"...","decision":"approve"}]}`; don't send it with the setup token. Status `installed` with `enabled: true` means installed; the `startup` field beside it reports the actual bring-up: `starting` while the container comes up, then `running`, or `failed` with the reason in `last_error`. Wait for `running`, then check the container with `docker ps --filter label=togavsu.module`. A failed start is retried with **Retry start** under the module on the admin tab; it starts the same module again instead of installing a second copy.

## Backups

```bash
curl $C "${A[@]}" -X POST $BASE/api/v1/backups               # 202 with status completed; answer has its id
curl $C "${A[@]}" $BASE/api/v1/backups                       # data[]: id, created_at, status, bytes, kind
```

The test restore has no core API. Run it inside the supervisor with `scripts/test-restore.sh`, as SKILL.md step 9 shows. Never call `POST /api/v1/restores` during setup; it replaces the live database.

## Tokens

```bash
curl $C "${A[@]}" $BASE/api/v1/api-tokens                     # data[]: id, name, revoked; check before revoking your own token
curl $C -H "Authorization: Bearer $T" -X DELETE $BASE/api/v1/api-tokens/$TOKEN_ID   # revoke the setup token last; 204 confirms it, and the token can't be used after
unset T
```
