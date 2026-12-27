# Docker Compose and Coolify installation

## Preserve existing deployment state

Starting point:

```yaml
services:
  cli-proxy-api:
    image: 'eceasy/cli-proxy-api:latest'
    container_name: cli-proxy-api
    restart: unless-stopped
    ports:
      - '8317:8317'
    volumes:
      - './config.yaml:/CLIProxyAPI/config.yaml'
      - 'cliproxy-auths:/root/.cli-proxy-api'
      - 'cliproxy-logs:/CLIProxyAPI/logs'
```

Add, do not replace:

```yaml
services:
  cli-proxy-api:
    image: 'eceasy/cli-proxy-api:latest'
    container_name: cli-proxy-api
    restart: unless-stopped
    ports:
      - '8317:8317'
    volumes:
      - './config.yaml:/CLIProxyAPI/config.yaml'
      - 'cliproxy-auths:/root/.cli-proxy-api'
      - 'cliproxy-logs:/CLIProxyAPI/logs'
      - 'cliproxy-plugins:/CLIProxyAPI/plugins'
    environment:
      CPA_PUSHOVER_APP_TOKEN: "${CPA_PUSHOVER_APP_TOKEN}"
      CPA_PUSHOVER_USER_KEY: "${CPA_PUSHOVER_USER_KEY}"

volumes:
  cliproxy-auths:
  cliproxy-logs:
  cliproxy-plugins:
```

The `cliproxy-plugins` named volume is mandatory for Plugin Store binaries to survive container recreation/redeploy.

## Coolify secrets

In the CPA service's environment settings, create:

```text
CPA_PUSHOVER_APP_TOKEN
CPA_PUSHOVER_USER_KEY
```

Mark both secret/sensitive. Enter values only in Coolify. Do not create a committed `.env` file containing them.

If Coolify injects variables directly without Compose interpolation, an equivalent safe Compose form is:

```yaml
environment:
  - CPA_PUSHOVER_APP_TOKEN
  - CPA_PUSHOVER_USER_KEY
```

Use whichever pass-through mode Coolify supports while keeping values outside source control.

## Merge CPA plugin config

Do not replace the existing `config.yaml`. Merge:

```yaml
plugins:
  enabled: true
  dir: "plugins"
  store-sources:
    - "https://raw.githubusercontent.com/NoorChasib/cpa-plugins/main/registry.json"
  configs:
    account-health-pushover:
      enabled: true
      priority: 20
      providers:
        - claude
        - codex
        - xai # Grok Build OAuth accounts
      scan-interval: 1m
      startup-grace: 30s
      transient-confirm-after: 10m
      unauthorized-confirm-after: 1m
      usage-recheck-delay: 10s
      notify-recovery: true
      notify-disabled: false
      notify-removed: false
      reminder-interval: 12h
      notification-coalesce-window: 5s
      removed-state-retention: 168h
      failure-notification-priority: 1
      recovery-notification-priority: 0
      pushover-app-token-env: CPA_PUSHOVER_APP_TOKEN
      pushover-user-key-env: CPA_PUSHOVER_USER_KEY
      pushover-app-token-file: ""
      pushover-user-key-file: ""
      pushover-device: ""
      management-url: ""
```

`priority: 20` controls plugin load/order only. This plugin never mutates OAuth credential priorities.

## Combined config with reset-priority

For a new installation, merge these settings into the existing `plugins` mapping **before** installing Reset Priority. Start it in dry-run mode so you can inspect the proposed order before allowing credential writes. Preserve the current dry-run choice when migrating an existing installation.

```yaml
plugins:
  enabled: true
  dir: "plugins"
  store-sources:
    - "https://raw.githubusercontent.com/NoorChasib/cpa-plugins/main/registry.json"
  configs:
    reset-priority:
      enabled: true
      priority: 10
      providers: [claude, codex]
      priority-floor: 100
      priority-step: 100
      refresh-interval: 1h
      dry-run: true

    account-health-pushover:
      enabled: true
      priority: 20
      providers: [claude, codex, xai]
      scan-interval: 1m
      pushover-app-token-env: CPA_PUSHOVER_APP_TOKEN
      pushover-user-key-env: CPA_PUSHOVER_USER_KEY
```

After checking the proposed order on the Reset Priority status page, set its `dry-run: false` only if you want to enable priority writes. Account Health monitors all three providers independently.

## Install and validate

1. Redeploy/restart CPA with the persistent plugin volume and secret variables.
2. Refresh Management Center → Plugin Store.
3. Install `account-health-pushover`.
4. Enable its config and restart/reload CPA.
5. Verify:

   ```bash
   docker exec cli-proxy-api ls -lahR /CLIProxyAPI/plugins
   docker logs --tail=200 cli-proxy-api
   ```

6. Open **Account Health Pushover** from the Management Center sidebar, or directly:

   ```text
   /v0/resource/plugins/account-health-pushover/status
   ```

   A remembered management key on the same CPA origin loads the full status automatically. Without a remembered key the page makes no management request. If your proxy supplies management authentication, select **Use reverse proxy sign-in** for one same-origin request. Otherwise, sign in to the management console with **Remember password** enabled and reload. A refusal leaves the public view in place and stops the request.

7. Click **Test notification** on the authenticated view (or invoke the authenticated Management API) and confirm Pushover receives the safe test message.
8. Click **Check now** (or invoke the authenticated Management API) and confirm Claude, Codex, and Grok accounts appear.
9. Recreate/redeploy the container and verify the plugin remains installed.

## Manual Linux install

Run `docker exec cli-proxy-api uname -m` to check the container architecture. Current releases offer Linux amd64 (`x86_64`). Follow the [manual install and checksum steps](../REFERENCE.md#manual-linux-install) for the same version shown in the combined Plugin Store catalog.

The five-platform `v0.4.0` bundle belongs to the [historical release format](../REFERENCE.md#historical-release-assets). A current ARM64 installation needs a compatible build from source.
