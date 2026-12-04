# Togavsu setup API calls

Every call goes to `https://<address>`, the address the stack was started with. JSON in and out. A bearer token works only on the routes in `api/openapi/v1/mcp-tools.json`; every route below is one of them except the setup and sign-in calls, which take no token.

## Reaching the install

Pick one way and use it for every call.

- Public certificate: plain `curl https://<address>/...`.
- Local certificate on Linux: `curl --cacert ./togavsu-local-root.crt https://<address>/...` (copy it out with `docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt ./togavsu-local-root.crt`).
- Local certificate on Windows: `curl.exe -k` against this install's own address only, or `Invoke-RestMethod -SkipCertificateCheck` in PowerShell 7. Never skip certificate checks for any other host.
- A public domain whose DNS doesn't point here yet: add `--resolve <address>:443:127.0.0.1` so the call reaches this computer.

The examples use Linux `curl` with these variables. Set `C` to the flags you picked.

```sh
BASE=https://<address>
C="--cacert ./togavsu-local-root.crt"   # or empty for a public certificate
```

In PowerShell, use `curl.exe` with the same arguments, or `Invoke-RestMethod -Method <M> -Uri $BASE/... -Headers @{Authorization="Bearer $T"} -ContentType application/json -Body (ConvertTo-Json -Compress $obj)`. Build JSON bodies with `jq -n` or `ConvertTo-Json`, never by pasting a secret into a string by hand.

## Health and setup state

```sh
curl -fsS $C $BASE/api/v1/health          # {"status":"ok","version":"..."}
curl -fsS $C $BASE/api/v1/setup           # {"ready":false,"setup_code_required":true} before setup
```

## Route B: first-run setup through the API

The code comes from `docker compose exec -T core /usr/local/bin/core setup-link`, which prints `https://<address>/setup?code=<code>`.

```sh
CODE=$(docker compose exec -T core /usr/local/bin/core setup-link | sed -n 's/.*[?&]code=\([^&]*\).*/\1/p')
# ADMIN_PW and PASSPHRASE hold what the person told you. Never echo them.
jq -n --arg code "$CODE" --arg firm "<firm name>" --arg tz "<time zone>" \
      --arg name "<admin name>" --arg email "<admin email>" \
      --arg pw "$ADMIN_PW" --arg pp "$PASSPHRASE" \
  '{setup_code:$code, firm_name:$firm, time_zone:$tz, admin_name:$name, admin_email:$email, password:$pw, backup_passphrase:$pp}' \
| curl -fsS $C -X POST $BASE/api/v1/setup -H 'Content-Type: application/json' --data-binary @-
```

A `201` answer with `"status":"totp_enrollment_required"` means setup is done; two-factor is offered, not required. Leave it for the person. `setup_code_invalid` means the code changed: run `setup-link` again. `already_set_up` means someone finished setup already.

Sign in and issue the setup token. The session lives in a cookie jar in a scratch folder; delete it afterwards.

```sh
JAR=$(mktemp)
CSRF=$(jq -n --arg e "<admin email>" --arg p "$ADMIN_PW" '{email:$e,password:$p}' \
  | curl -fsS $C -c "$JAR" -X POST $BASE/api/v1/auth/login -H 'Content-Type: application/json' --data-binary @- \
  | jq -r .csrf_token)
TOK=$(curl -fsS $C -b "$JAR" -X POST $BASE/api/v1/api-tokens -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d '{"name":"togavsu-setup","scopes":["settings:read","settings:write","modules:read","modules:write","ai:admin","backups:admin","tokens:read","tokens:write","updates:admin"]}')
T=$(printf %s "$TOK" | jq -r .secret); TOKEN_ID=$(printf %s "$TOK" | jq -r .token.id)
rm -f "$JAR"; unset ADMIN_PW PASSPHRASE CODE TOK CSRF
```

If login answers a status other than a signed-in session (for example `totp_required`), the account already has two-factor on; use route A instead.

From here on every call sends `-H "Authorization: Bearer $T"`. Writes with a bearer token need no CSRF header.

```sh
A=(-H "Authorization: Bearer $T" -H 'Content-Type: application/json')
```

## Settings

```sh
curl -fsS $C "${A[@]}" "$BASE/api/v1/settings?tab=<tab>"         # list a tab: key, value, default, help
curl -fsS $C "${A[@]}" $BASE/api/v1/settings/<key>                # one setting
curl -fsS $C "${A[@]}" -X PATCH $BASE/api/v1/settings/<key> -d '{"value": <json value>}'
```

Values are typed: strings in quotes, numbers and booleans bare (`{"value":587}`, `{"value":true}`).

## Mail

```sh
for kv in 'mail.smtp_host "<host>"' 'mail.smtp_port <port>' 'mail.smtp_username "<user>"' \
          'mail.smtp_from "<from address>"' 'mail.smtp_starttls true'; do
  set -- $kv; curl -fsS $C "${A[@]}" -X PATCH $BASE/api/v1/settings/$1 -d "{\"value\":$2}"
done
jq -n --arg p "$SMTP_PW" '{password:$p}' | curl -fsS $C "${A[@]}" -X PUT $BASE/api/v1/mail/smtp-password --data-binary @-   # 204
unset SMTP_PW
curl -fsS $C "${A[@]}" -X POST $BASE/api/v1/mail/test -d '{"to":"<address>"}'   # 202 {"accepted":true}; 400 says why
```

## AI provider

```sh
jq -n --arg k "$AI_KEY" '{api_key:$k}' \
  | curl -fsS $C "${A[@]}" -X PUT $BASE/api/v1/ai/providers/<anthropic|openai>/key --data-binary @-
# openai_compatible and local also take base_url:
#   jq -n --arg k "$AI_KEY" --arg u "<https://host/v1>" '{api_key:$k, base_url:$u}'
unset AI_KEY
curl -fsS $C "${A[@]}" -X POST $BASE/api/v1/ai/providers/<provider>/check   # {"ok":true} or {"ok":false,"detail":...}
curl -fsS $C "${A[@]}" -X PATCH $BASE/api/v1/settings/ai.primary_provider -d '{"value":"<anthropic|openai|compatible|local>"}'
curl -fsS $C "${A[@]}" -X PATCH $BASE/api/v1/settings/ai.primary_strong_model -d '{"value":"<model>"}'
curl -fsS $C "${A[@]}" -X PATCH $BASE/api/v1/settings/ai.primary_fast_model -d '{"value":"<model>"}'
```

## Modules

```sh
curl -fsS $C "${A[@]}" $BASE/api/v1/trusted-signing-keys          # keys the core trusts for module packages
curl -fsS $C -H "Authorization: Bearer $T" -X POST $BASE/api/v1/modules -F "package=@<dir>/<module>.signed.json"
#   202: {"id":..., "status":"awaiting_approval", "permissions":[{"scope","reason","required","approved"}], ...}
curl -fsS $C "${A[@]}" -X POST $BASE/api/v1/modules/<id>/permissions \
  -d '{"decisions":[{"scope":"<scope>","decision":"approve"}]}'  # one entry per scope the person accepted
curl -fsS $C "${A[@]}" $BASE/api/v1/modules                         # data[]: id, name, version, enabled, status
```

A required permission that's declined leaves the module uninstalled. Status `installed` with `enabled: true` is done; then check the container with `docker ps --filter label=togavsu.module`.

## Backups

```sh
curl -fsS $C "${A[@]}" -X POST $BASE/api/v1/backups               # makes one now; answer has its id
curl -fsS $C "${A[@]}" $BASE/api/v1/backups                       # data[]: id, created_at, status, bytes, kind
```

The test restore has no core API yet. Run it inside the supervisor with `scripts/test-restore.sh`, as SKILL.md step 9 shows. Never call `POST /api/v1/restores` during setup: it replaces the live database.

## Tokens

```sh
curl -fsS $C "${A[@]}" $BASE/api/v1/api-tokens
curl -fsS $C -H "Authorization: Bearer $T" -X DELETE $BASE/api/v1/api-tokens/$TOKEN_ID   # revoke the setup token last
unset T
```
