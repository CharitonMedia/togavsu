# Set up HTTPS for a Pasu model connection

You can install and use Togavsu without a local model. Public model endpoints require HTTPS. For local models, prefer HTTPS when available.

HTTP works without an override on loopback, for example `http://127.0.0.1:11434/v1`. In Docker this points inside Core. For a private LAN IP, Tailscale IP or supported Tailscale name, select **Local / private** and explicitly allow HTTP on that named connection. For standalone Doc Tender, enable **Allow private HTTP for Doc Tender** in Admin → AI. Both options default off. HTTP provides no TLS protection for client data or API keys. Only enable it on a trusted network. Do not bypass certificate verification to make it work.

There are two connections, with different audiences:

| Connection | Who needs to reach it | What to set up |
|---|---|---|
| Your browser or a client's browser → Togavsu | Staff, or clients if you enable the client portal | Use the [Togavsu install guide](INSTALL.md#certificates). For an internet-facing client portal, use your firm's public hostname and a publicly trusted certificate. |
| Togavsu Core → your model | The one machine or container running Core | Use the model's verified HTTPS address. Keep a self-hosted model private. Do not forward its port from the internet or attach it to your public client portal. |

The portal's certificate does not cover a model at a different address. An HTTPS model connection protects traffic in transit; it does not change a provider's retention or training terms. Set those separately in the model's contract record.

## Pick the simplest setup you already have

1. **A hosted provider:** Choose its named provider in Admin → AI, or enter its published OpenAI-compatible HTTPS base for an approved compatible endpoint. No local certificate work is needed. Enter its key only in the desktop Admin → AI form.
2. **A local model, with Tailscale already on the computers:** Reuse the model host's existing private HTTPS address. If the model only listens on a machine-local port, [Tailscale Serve](https://tailscale.com/docs/features/tailscale-serve) can give it a private HTTPS address without opening a router port or requiring you to buy or manage a certificate. Use **Serve**, not **Funnel**. Restrict access to the devices or users that should use the model. Use a generic device name if your deployment requires privacy about machine names: [Tailscale explains which names enter certificate transparency logs](https://tailscale.com/docs/how-to/set-up-https-certificates). The model's backend should stay on the model machine; do not forward it to an HTTP address on another computer.
3. **The same computer or a small LAN without Tailscale:** Use the model application's own TLS listener if it has one. Otherwise ask your IT assistant to set up one HTTPS listener on the model machine only, using a trusted certificate for its exact private IP address. That can be `127.0.0.1` only when Togavsu Core and the endpoint share the same network namespace, or a stable private LAN IP the Core container can reach. The certificate must include that IP as an IP subject alternative name. If using a private CA, trust its public root in the operating system or container where **Core** runs, not just in your browser. [Caddy's local HTTPS documentation](https://caddyserver.com/docs/automatic-https#local-https) describes this option if the model software has no HTTPS listener. Do not copy the CA private key to Core.

For **Local / private** connections, Pasu takes a numeric private address or an existing Tailscale HTTPS name. For example, enter `https://100.64.0.10:8443/v1` only if the certificate covers that exact IP, or `https://model.example-tailnet.ts.net:8443/v1` if that is the actual hostname shown by Tailscale. Do not replace a certificate hostname with its IP. The URL must end in `/v1`; do not enter the `/models` endpoint itself. In Docker, `127.0.0.1` inside Core normally means the **Core container**, not the host computer. Use an address reachable from Core rather than switching to host networking or opening extra ports just to make a test pass.

## Check it before using client material

1. From the Togavsu Core host or its container, verify the exact HTTPS URL with ordinary certificate validation. For a keyless endpoint, a simple check is `curl --fail --show-error https://MODEL-HOST:PORT/v1/models` (use `curl.exe` from PowerShell). For an endpoint requiring a key, a 401 without a key can confirm the handshake and that the service is reachable, but not that credentials work. Never put a key in a test transcript.
2. On desktop, open **Admin → AI → Named inference connections**. Enter that HTTPS base. For a private endpoint, choose **Local / private OpenAI-compatible**. Save the connection and use **Check models**. This fetches model IDs, not client material. It does not approve any models.
3. If it cannot connect, check the address from **Core** first. A hostname mismatch means the certificate covers a different name. An unknown authority means Core does not trust the issuing certificate. An expired certificate needs renewal. Fix the cause instead of disabling verification. If using private trust in a container, make the trust configuration persist through container replacement and normal updates.
4. Once discovery passes, approve the exact model and its allowed uses. Test with synthetic text. Keep the model off for real work until the endpoint, credentials, and applicable contract terms are confirmed. If only the model check fails, the rest of Togavsu can still be used.

## Copy this to your IT assistant

> Set up or verify trusted HTTPS for the model endpoint used by my Togavsu installation. First identify where Togavsu Core runs (including whether it is in Docker), where the model listens, and whether the model already has a trusted HTTPS URL or an existing Tailscale Serve address. Prefer what is already there. Do not change my public Togavsu or client portal address. Do not open router ports, use Tailscale Funnel, expose the model to the internet, disable TLS verification, or send client material or secrets in tests. If there is no existing route, tell me what you recommend for this one computer or small LAN and ask before installing software, changing trust or firewall settings, or restarting any service. Then verify the exact certificate and model-list reachability from the Core runtime, using only synthetic data. Provide the verified `https://…/v1` base URL I should enter in Admin → AI, and tell me what will renew the certificate and how to undo your changes.
