# dyndns-multiplexer-iid6support

Self-hosted lightweight DynDNS multiplexer for routers like FritzBox. Forwards update requests to multiple providers, supports IPv4/IPv6, custom client addresses via IPv6 Interface ID (IID) and ISP prefix. Easy config via environment variables and Docker.

## Introduction
Many routers (such as FritzBox) only allow configuration of a single DynDNS endpoint. Typically, only the router's own IPv6 address is sent to the DynDNS provider—there is no client-side way to forward individual IPv6 addresses from clients (e.g., reverse proxies or internal hosts). Some DynDNS providers offer zone management, and there are various container solutions that periodically check the client's IP address via PULL requests.  
This project takes a different approach: it does not use PULL, but acts as a self-hosted webhook, allowing you to update multiple DynDNS providers and domains at once. It also enables direct assignment of custom client IPv6 addresses using the Interface ID (IID, "Interface Identifier") and the ISP-assigned IPv6 prefix.

**Successfully tested with the DynDns Services of:**
- [ddnss.de](https://ddnss.de/) (tested 09/2025)
- [strato.com](https://www.strato.com/) (tested 09/2025)

## Features
- HTTP endpoint `/update` for DynDNS update requests
- Forwards requests to multiple DynDNS providers (configured via environment variable)
- Provider config supports URI templates and placeholders (`<domain>`, `<ipaddr>`, `<ip6addr>`, `<ip6lanprefix>`, `<dualstack>`, `<username>`, `<passwd>`)
- Special IPv6 support: If a [provider configuration](#example-provider-configuration) has an Interface ID (IID), the IPv6 address is constructed from prefix + IID
- Access control via environment variables
- Sensitive data masked in logs
- DynDNS v2 protocol status/severity mapping
- Optional [webhook notifications](#webhook-notifications) with one summary per update
- Example integration with FritzBox and similar routers

## Quickstart
1. Create a [docker-compose.yml](examples/docker-compose.yml) on any client in your network,  
  Set environment variables:
   - `USER_PASSWORD`: required
   - `PROVIDERS`: JSON array of provider configs ([see below](#example-provider-configuration))
2. Run the [docker-compose.yml](examples/docker-compose.yml)
3. Change the DynDNS configuration on your router.  
    For the FritzBox for example, navigate to
    `http://fritz.box/ → Internet → Permit Access → DynDNS`  
    - **Update-URL**:  
      ```sh
      # Replace 'ip-to-your-container-host' with the IP address of the client running this container
      http://ip-to-your-container-host:8085/update?username=<username>&passwd=<passwd>&domain=<domain>&ipaddr=<ipaddr>&ip6addr=<ip6addr>&ip6lanprefix=<ip6lanprefix>&dualstack=<dualstack>
      ```
    - **Domain name**: `dyndns.multiplexer.internal` *(defined in [env.](#environment-variables)`USER_DOMAIN_NAME`)*
    - **User name**: `user` *(defined in [env.](#environment-variables)`USER_NAME`)*
    - **Password**: The value defined in the [env.](#environment-variables)`USER_PASSWORD`
4. Check if the IP addresses behind the specified domains (environment variable `PROVIDERS`) have been updated

## How it works
- The `/update` endpoint accepts all relevant query parameters:
  - `username`, `passwd`, `domain` (required)
  - `ipaddr`, `ip6addr` (at least one required)
  - `ip6lanprefix`, `dualstack` (optional)
- Placeholders in the provider URI are replaced at runtime:
  - `<username>`, `<passwd>`, `<domain>`: values from provider config
  - `<ipaddr>`, `<ip6lanprefix>`, `<dualstack>`: values from query parameters
  - `<ip6addr>`: If `iid6` is set in the provider, `<ip6lanprefix>` + `iid6` is used *(You may want to take a look at the [IID requirements](#requirements-for-ipv6-iid-interface-identifier))*; otherwise, the value from `ip6addr`

## Example Provider Configuration

Each provider configuration is a JSON object with the following attributes:

| Attribute   | Type   | Required | Description |
|-------------|--------|----------|-------------|
| uri         | string | yes      | The provider update URL. Supports placeholders: `<username>`, `<passwd>`, `<domain>`, `<ipaddr>`, `<ip6addr>`, `<ip6lanprefix>`, `<dualstack>`. |
| username    | string | strongly recommended | Username for the provider (used for placeholder `<username>`). You may also insert the value directly in the `uri`, but it is strongly recommended to use the attribute: only then will the value be masked in logs and not exposed in plain text. |
| passwd      | string | strongly recommended | Password for the provider (used for placeholder `<passwd>`). You may also insert the value directly in the `uri`, but it is strongly recommended to use the attribute: only then will the value be masked in logs and not exposed in plain text. |
| domain      | string | no      | Domain to update (used for placeholder `<domain>`). |
| iid6        | string | no       | Optional IPv6 Interface ID. If set, `<ip6addr>` is constructed from `<ip6lanprefix>` + `iid6`. Examples: `::cafe:babe:dead:beef`, `::a`
| delay_ms    | int    | no       | Optional delay in milliseconds before the request is sent to the provider. If set, the application waits the specified time before making the request. This is especially useful if you send multiple requests to the same DynDNS provider in quick succession, as it can help prevent HTTP 429 (Too Many Requests) errors due to rate limiting or protection mechanisms. |
| description | string | no       | Optional free text for documentation purposes. Not evaluated by the application. |

```json
[
  {
    "uri": "https://my.ddns.provider/upd.php?user=<username>&pwd=<passwd>&host=<domain>&ip=<ipaddr>&ip6=<ip6addr>",
    "username": "example" ,
    "passwd": "anotherExample",
    "domain": "exampledomain.my.domain",
    "iid6": "::cafe:babe:dead:beef",
    "description": "Example provider configuration with custom iid6"
  },
  {
    "uri": "https://another.ddns.provider/upd.php?user=<username>&pwd=<passwd>&host=<domain>&ip=<ipaddr>&ip6=<ip6addr>",
    "username": "custom" ,
    "passwd": "pwd",
    "domain": "anotherdomain.other.domain",
    "description": "Example provider configuration without custom iid6"
  },
  {
    "uri": "https://www.ddnss.de/upd.php?user=<username>&pwd=<passwd>&host=<domain>&ip=<ipaddr>&ip6=<ip6addr>",
    "username": "example" ,
    "passwd": "$$anotherExampleWithEscapedDollarSign",
    "domain": "worked.with.ddnss.de",
    "iid6": "::cafe:babe:dead:beef",
    "delay_ms": 50
  },
  {
    "uri": "https://<username>:<passwd>@dyndns.strato.com/nic/update?hostname=<domain>&myip=<ipaddr>,<ip6addr>",
    "username": "example" ,
    "passwd": "anotherExample",
    "domain": "worked.with.strato.com",
    "iid6": "::cafe:babe:dead:beef"
  }
]
```

If the `username`, `passwd` or anything else in your configuration uses a dollar sign `$`:  
Note that in Docker-Compose you need to escape the dollar sign `$` with a second dollar sign `$$`.

## Example docker-compose
See [examples/docker-compose.yml](examples/docker-compose.yml) for a full configuration example.

Published images and their tags are available on [Docker Hub](https://hub.docker.com/r/0to99/dyndns-multiplexer-iid6support).

Published releases are available as `latest` and by version. Set `image: 0to99/dyndns-multiplexer-iid6support:edge` in your Compose file to try the most recent `main` build that passed the Go and Docker smoke tests. The `edge` tag moves as new builds pass.

### Verify image provenance (optional)

Build attestations have been published for all stable releases since `v1.0.0` and are generated for Edge builds. See the [attestations on GitHub](https://github.com/0-99/dyndns-multiplexer-iid6support/attestations). To verify an image using the [GitHub CLI](https://cli.github.com/manual/gh_attestation_verify), run the following command after authenticating with GitHub and Docker Hub:

```bash
gh attestation verify oci://docker.io/0to99/dyndns-multiplexer-iid6support:edge \
  --repo 0-99/dyndns-multiplexer-iid6support \
  --signer-repo 0-99/dyndns-multiplexer-iid6support
```

Replace `:edge` with a stable version tag. To verify an immutable image reference, use `@sha256:<digest>` instead of a tag. This check is optional and is not required for installation.

## Environment Variables
- `DYNDNS_LISTEN_ADDR`: HTTP listen address (optional, default `:8080`). Use `127.0.0.1:0` to bind to loopback on an OS-assigned port.
- `USER_NAME`: Username for incoming requests (optional, default `user`)
- `USER_PASSWORD`: Password for incoming requests (required)
- `USER_DOMAIN_NAME`: Domain for incoming requests (optional, default `dyndns.multiplexer.internal`)
- `PROVIDERS`: JSON array of [provider configs](#example-provider-configuration)
- `LOG_VERBOSE`: Enables verbose logging (optional, default: false). *Use with caution. Sensitive information may be logged if this is **true**.*
- `CA_BUNDLE_CHECK_INTERVAL`: Interval for detecting changes to the CA bundle. Omit it or use `0` to disable checks. Use a Go duration such as `24h` for daily checks or `168h` for weekly checks.

## TLS trust for outgoing requests

The image includes a CA bundle for HTTPS requests to providers and webhook receivers. To use the Docker host's CA bundle, mount its certificate directory read-only into the DynDNS service. The following example uses the standard path on Raspberry Pi OS and Debian:

```yaml
volumes:
  - /etc/ssl/certs:/etc/ssl/certs:ro
```

To restart automatically after a bundle change, add `CA_BUNDLE_CHECK_INTERVAL: '24h'` to the service's `environment` and use `restart: unless-stopped`, as in the Compose example. DynDNS checks `/etc/ssl/certs/ca-certificates.crt`, or the file selected by `SSL_CERT_FILE`. When it detects a changed bundle containing valid PEM certificates, DynDNS lets active HTTP requests finish within its shutdown timeout and exits. Docker starts the same container again, and the new process loads the updated bundle. An unreadable bundle or one without valid certificates is logged and checked again at the next interval. You can also apply a CA update with a manual container restart.

To add a private CA alongside the image's bundle, mount a directory containing its PEM certificate and point `SSL_CERT_DIR` at it:

```yaml
volumes:
  - ./custom-cas:/custom-cas:ro
environment:
  SSL_CERT_DIR: /custom-cas
```

Restart the container after changing certificates in this additional directory. The automatic interval checks the bundle file.

## Webhook notifications

Set `NOTIFICATION_WEBHOOK_URL` to enable notifications. After an authenticated, valid update, the multiplexer evaluates the results of all providers together and sends at most one JSON `POST` to that URL.

| Environment variable | Description |
|----------------------|-------------|
| `NOTIFICATION_WEBHOOK_URL` | Full HTTP(S) destination URL, including the endpoint path. Omit it to disable notifications. |
| `NOTIFICATION_LEVEL` | Minimum level to send: `debug`, `info` (default), or `error`. |
| `NOTIFICATION_WEBHOOK_HEADERS` | Optional JSON object of HTTP header names and string values. Content-Type defaults to `application/json`. |
| `NOTIFICATION_WEBHOOK_BODY_TEMPLATE` | Optional Go text template for the JSON request body. When omitted, the webhook sends the complete event as JSON. |

| Level | Event |
|-------|---------------|
| `error` | At least one provider failed, including a partial failure. |
| `info` | The multiplexer started successfully, or at least one provider confirmed a change (`good`) and every provider succeeded. |
| `debug` | All providers returned `nochg` or `ok`, so none confirmed a change. |

The configured level also includes every higher level. A startup event is queued once per process start after the DynDNS configuration loads successfully and the server binds its port. The `/health` endpoint only reports the service status.

The default JSON contains `type`, `level`, `title`, `message`, and `providers`. Startup events have type `dyndns.startup` and an empty provider list. Update events have type `dyndns.update` and contain results for **all** providers from the current request, so a repeated failure can produce a new notification on each call. Each provider result contains a one-based `index`, the configured `domain` when present, the matched DynDNS `status`, and an optional `error` with a short reason such as an HTTP failure. For a successful `good` reply, the result also includes any valid `ipv4` and `ipv6` addresses sent through the provider's placeholders, including IPv6 addresses derived from an IID. The provider's reply confirms that an update changed something but does not identify which address changed. Provider credentials, raw replies, and update URLs are excluded.

Delivery runs in the background with a bounded in-memory queue and a five-second HTTP timeout. Delivery failures and dropped events are logged. Events are sent on a best-effort basis without application-level retries or persistence. Invalid webhook configuration disables notifications and is logged while the DynDNS endpoints continue to operate.

### Gotify example

Create an application in Gotify and supply its application token as `DYNDNS_GOTIFY_TOKEN` in your Compose environment. Add these entries to the DynDNS service's existing `environment` block:

```yaml
environment:
  NOTIFICATION_WEBHOOK_URL: https://gotify.example.com/message
  NOTIFICATION_LEVEL: info
  NOTIFICATION_WEBHOOK_HEADERS: >-
    {"X-Gotify-Key":"${DYNDNS_GOTIFY_TOKEN}"}
  NOTIFICATION_WEBHOOK_BODY_TEMPLATE: |
    {
      "title": {{ json .Title }},
      "message": {{ json .Message }},
      "priority": {{ if eq .Level "error" }}8{{ else }}5{{ end }}
    }
```

In a template, use `.Type`, `.Level`, `.Title`, `.Message`, and `.Providers` to access event fields. The `json` helper encodes its argument as a JSON value, including surrounding quotes and escaping for strings. Use it directly as shown above. See the [Gotify push message documentation](https://gotify.net/docs/pushmsg) for details about the application token and endpoint.

## Development
- From `src/go`, use `go run .` to start the application, or `go test -count=1 ./...` to build and exercise it against local provider and webhook stubs.

## Requirements for IPv6 IID (Interface Identifier)
To use custom IPv6 addresses for a client, the IID (Interface Identifier) must be **stable** and predictable.

In a ***Debian-based system*** using the ***Network Manager (nmcli)***, this can be achieved as follows

1. Find the name of the relevant connection, e.g. for "eth0"
    ```bash
    nmcli -p c
    ```
    Let's assume the name is `Wired connection 1`. ***This value is used as an example in the following commands.***

2. Show the **ipv6.addr-gen-mode** configuration for the selected connection.
    ```bash
    # Replace 'Wired connection 1' with the relevant value from step 1
    nmcli -p c show "Wired connection 1" | grep "ipv6.addr-gen-mode"
    ```

4. If the value is "stable-privacy", then a new IID is generated by the client each time the ISP reassigns the IPv6 prefix.  
    While this is good for privacy, it is unsuitable for access from the Internet.  
    **We use the eui64 method instead.**  
    In the default configuration, the *client's MAC address* is used for IID generation.  
    While this can be retained, I suggest **assigning a separate IID**.  
    For this purpose, for example, the client part of the client's IPv4 address in your own network can be used.  
    Let's assume the client's IPv4-Address is `192.168.24.11/24`, then the client part is the value `11` (as a hex value it is `a`), then the value for the assignment is `::a`. This is the value you can define in the `iid6`-Section for a [provider](#example-provider-configuration)

5. **Make sure that this value is not used by any other client in your network.**  
    If you use Unique Local Addresses (ULA) in your network, for example with the ULA-prefix "fd", than you can use.  
    ```bash
    # Replace '::a' with the relevant value from step 3
    ping "fd::a"
    ```

6. **Set the stable IID on the client**  
> [!WARNING]  
> If **Unique Local Addresses (ULA)** is active in your network, the ULA IPv6 address for this client will also change. If the client uses a DNS resolver such as "pi-hole," the changed ULA IPv6 address must be re-entered in the router.

> [!CAUTION]  
> The actions described here are carried out at your own responsibility. Outcomes may vary depending on your environment, and there is no guarantee regarding safety, reliability, or results.

    ```bash
    # Replace 'Wired connection 1' with the relevant value from step 1
    # Replace '::a' with the relevant value from step 3
    sudo nmcli c mod "Wired connection 1" ipv6.addr-gen-mode eui64
    sudo nmcli c mod "Wired connection 1" ipv6.method auto
    sudo nmcli c mod "Wired connection 1" ipv6.token "::a"
    sudo nmcli c up "Wired connection 1"
    # Check if the configuration is set correctly
    # Wait a while so that the network addresses can be recreated
    sleep 5
    nmcli -p c show "Wired connection 1" | grep "ipv6\|IP6"
    ```

> [!NOTE]  
> If you want to reset these settings later, you can restore them using the following commands
> ```bash
> # Replace 'Wired connection 1' with the relevant value from step 1
> sudo nmcli c mod "Wired connection 1" ipv6.token ''
> sudo nmcli c mod "Wired connection 1" ipv6.addr-gen-mode stable-privacy
> sudo nmcli c mod "Wired connection 1" ipv6.method auto
> sudo nmcli c up "Wired connection 1"
> # Check if the configuration is set correctly
> # Wait a while so that the network addresses can be recreated
> sleep 5
> nmcli -p c show "Wired connection 1" | grep "ipv6\|IP6"
> ```

6. (optional) As mentioned in point 5: If **Unique Local Addresses (ULA)** is active in your network, the ULA IPv6 address for this client will also change. If the client uses a DNS resolver such as "pi.hole," the changed ULA IPv6 address must be re-entered in the router.  
    You can find the ULA IPv6 address with the following command
    ```bash
    # get ULA IPv6 address
    nmcli -p c show "Wired connection 1" | grep "IP6\.ADDRESS" | grep "fd"
    ```
> [!TIP]  
> Restarting the router is recommended so that all clients receive the updated DNS address.
> *(you can do this after **step 8**)*

7. For routers such as the FritzBox, the **IID (Interface Identifier)** assigned to the client must now be overwritten in the router configuration.  
> [!IMPORTANT]  
> On routers like FritzBox, the global IPv6 address assigned to a client is typically constructed from the ISP-assigned prefix and the client's IID. For DynDNS to work with custom client addresses, the IID in the router configuration (usually the last 64 bits) must match the IID of the global client IPv6 address.

* For the FritzBox for example, navigate to
`http://fritz.box/ → Home network → Network → edit the relevant client`

> [!CAUTION]  
> The actions described here are carried out at your own responsibility. Outcomes may vary depending on your environment, and there is no guarantee regarding safety, reliability, or results.

* Overwrite the ***IPv6 Interface-ID*** with the relevant value from **step 3**. For the example from step 3 it is `::0:0:0:a`

8. Check the router's port forwarding configuration to make sure the correct IID (Interface Identifier) is being used. If not, reconfigure port forwarding.
> [!TIP]  
> Restarting the router is recommended

## License
[MIT](LICENSE)


