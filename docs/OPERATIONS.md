# Operations Guide

## WebSocket Heartbeat

The WebSocket server (`market/ws/server.go`) implements a heartbeat mechanism to detect and clean up dead connections.

### Configuration

| Environment Variable | Default | Description |
|---|---|---|
| `WS_HEARTBEAT_INTERVAL_SECS` | `30` | Interval (in seconds) between ping frames sent to each client |

### Behavior

1. **Ping interval**: The server sends a WebSocket ping frame to each connected client every `WS_HEARTBEAT_INTERVAL_SECS` seconds (default: 30s).

2. **Pong tracking**: Each client connection tracks the timestamp of its most recent pong response. The client's gorilla WebSocket library automatically responds to ping frames with pong frames.

3. **Idle disconnect**: If a client does not respond with a pong within two heartbeat intervals (2 × `WS_HEARTBEAT_INTERVAL_SECS`), the server closes the connection with a `1008 Policy Violation` close message containing "idle timeout".

4. **Read deadline**: The read deadline on each connection is set to two heartbeat intervals. If no message or pong is received within that window, the connection is considered stale.

5. **Connection count**: The `Hub` tracks the number of active connections atomically. This count is exposed via:
   - `Hub.ActiveConnections()` method
   - The `/health` endpoint as `active_connections`

### Health Endpoint

```
GET /health
```

Response:
```json
{
  "status": "ok",
  "service": "tent-market",
  "time": 1718800000,
  "active_connections": 3
}
```
