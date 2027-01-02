<img src=".github/assets/privacy.png" width="512" alt="JustRay (Privacy)">

### Privacy Policy

Last updated: January 2, 2027

JustRay is an open-source VPN and proxy client for Linux, macOS and Windows. It does not provide servers, subscriptions or user accounts.

### Data collection

JustRay does not send telemetry, usage statistics or crash reports to the project.

### Local data

| Platform | Location |
| --- | --- |
| Linux | `$XDG_CONFIG_HOME/justray/` or `~/.config/justray/` |
| macOS | `~/Library/Application Support/justray/` |
| Windows | `%APPDATA%/justray/` |

### Network connections

- **Proxy traffic:** Your routing rules determine which traffic passes through the selected server. The provider's privacy policy applies.
- **Subscriptions:** Providers see the source IP address of each request. JustRay refreshes subscriptions every six hours by default.
- **Device data:** Subscription requests include the JustRay version, OS name and, when available, OS version, device model and `X-Hwid`. JustRay derives `X-Hwid` from the machine ID and hostname. On redirects to another host, it drops the version, OS and model headers and recalculates `X-Hwid` for that host.
- **DNS:** JustRay uses `https://1.1.1.1/dns-query` by default. The DNS provider can see the domain names it resolves.
- **Latency:** By default, JustRay sends a request to `http://www.gstatic.com/generate_204` through each tested node. It includes the JustRay version and OS name.

### Contact

luynar@0xteam.cc
