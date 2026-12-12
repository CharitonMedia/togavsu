# Matter Clock (sample module)

Matter Clock shows the hours worked on each of the viewer's matters this month. The core's tests run it as their sample module; it isn't part of the release. Copy it when you start a module of your own.

- `widgets`: "Hours this month" at `/widget` lists the viewer's matters with hours worked this month. Clicking it opens the module's `hours` tab.
- `tabs`: `hours` on the home screen and `matter` ("Hours and target") on the matter screen.
- `help`: one page under the "Matter Clock" heading for the widget and the tab.
- `data`: migration `0001_matter_targets.sql` creates `matter_targets` in the module's own schema (`mod_matter_clock`), keyed by `core.matters(id)` with `ON DELETE RESTRICT`. The manifest declares it as the `targets` extension of matters, read with `GET /api/v1/matters/{id}?include=matter-clock.targets`. It also publishes the `monthly_targets` view, which another module reads under `views:matter-clock.monthly_targets:read`.
- `events`: subscribes to `time_entry.*` and `matter.created`. `/events` checks each webhook signature and records each event once in `received_events`.
- `container.quiesce`: `/quiesce` answers the core's quiesce and resume calls around a backup with `modulekit.Quiescer`, and every write request waits while the module is quiet. Matter Clock keeps no data folder; it serves the call as a sample.

Core records come only through the core API, using the module's scoped token plus the frame's context token, and the core answers with exactly what that viewer may see. The module's own database login reaches only its own schema.

## Build, sign, and install

Run these from the repository root. Use a throwaway test key, never a real one.

1. Make the key. `signing.key` holds a base64 Ed25519 seed:

   ```sh
   head -c 32 /dev/urandom | base64 > signing.key
   ```

2. Build the image and push it to a registry your test install can pull from:

   ```sh
   docker build -f examples/matter-clock/Dockerfile -t <registry>/togavsu-matter-clock .
   docker push <registry>/togavsu-matter-clock
   ```

3. In `examples/matter-clock/package/togavsu-module.yaml`, set `container.image` to `<registry>/togavsu-matter-clock` and `container.digest` to the `sha256:` digest `docker push` printed. The digest in the file now is a placeholder.

4. Sign the package. The command prints the PEM public key you'll need next:

   ```sh
   go run ./examples/matter-clock/cmd/matter-clock package -key signing.key -out matter-clock.signed.json
   ```

5. Add that PEM public key as a trusted signing key on the Modules tab, or with `POST /api/v1/trusted-signing-keys` and its `name` and `public_key_pem`.
6. Install `matter-clock.signed.json` on the Modules tab under **Install from a file**, or with `POST /api/v1/modules` and the file as `package`. The file holds the `.tar.gz` package, its digest, and an Ed25519 signature over its exact bytes.
7. Approve its permissions.

The `package` subcommand signs with the public module kit (`pkg/modulekit`). `go run ./cmd/togavsu-module package -dir examples/matter-clock/package -key signing.key -out matter-clock.signed.json` writes the same bytes.

## Tests that use it

`pkg/modulekit/coretest/coretest_pg_test.go` installs Matter Clock through the module kit's harness, the same way a module repository's own tests do ([module kit guide](../../docs/modules/MODULE-KIT.md)), then removes it.

The tests in `internal/modules/*_pg_test.go` build and sign the package with a generated key and install it on a running core against Postgres. From there they drive the widget, the tabs, include reads, events, updates, and uninstall.
