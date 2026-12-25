# Build your own client

The desktop app, the web page and the TUI are clients of the daemon's local API, and nothing stops you from adding one: a menu bar item, a different app, a lamp that glows while the agent works. Give this file to your agent and say what you want.

[Hearth](https://github.com/nickspopov/hearth) is an example: a native macOS app in its own repository that needed no change in Stead.

> **The local API is not stable.** It is what our own clients use, and it can change in any release without notice. Write down the Stead version that you built against, ignore fields that you do not know, and expect to repair your client after an update.

For a script that gives the agent work and waits, `stead ask` is simpler: see [Driving an agent from another program](agent-api.md).

## Where the contract is

Read the source at the commit of the release that you run (`Release:` in `stead status`):

- `internal/localapi/*.go`: every type, with comments on its meaning. `internal/localapi/fixtures/*.json`: examples of the answers.
- `internal/localapi/apiserver/server.go`: the list of routes.
- `internal/localclient/`: a small Go client. It shows how to check the socket, read events and reconnect.

## Connect

HTTP/1.1 over a Unix socket. `ROOT` is the host root, normally `~/.stead`; for a single home without a host it is that home.

```sh
root=$(cd ~/.stead && pwd -P)
socket=/tmp/stead-$(id -u)/$(printf %s "$root" | shasum -a 256 | cut -d' ' -f1)/control.sock
curl --unix-socket "$socket" http://stead/v1/info
curl --unix-socket "$socket" http://stead/v1/profiles
```

- **Whoever can use the socket is the owner.** There is no smaller permission: the client can run code as you. Check that the socket belongs to the current user and is closed to others, and never forward it to a network.
- Requests that come from a browser page are refused. A page needs a server of its own in between, with its own access control.
- `protocol_version` in `/v1/info` must be the one that you know (now 2). `capabilities` says what this daemon can do, `limits` how large a page or a message may be.

Everything below is under `/v1/profiles/{profile}`, one profile per agent.

## Read

| What | Route |
|---|---|
| Conversations, newest activity first, by pages | `GET /conversations?limit=&cursor=` |
| One conversation: state, queue, newest rows | `GET /conversations/{id}/snapshot` |
| Older rows | `GET /conversations/{id}/history?before=` |
| The Resident's chat (`conversation.resident` is set) | `GET /conversations/{id}/chat?before=` |
| The rest of a text marked `truncated` | `GET /conversations/{id}/messages/{message}/content?field=&offset=` |
| Subagents, due reminders, search | `GET /work`, `GET /reminders`, `GET /search?q=` |

`GET /v1/events` (not under a profile) is a stream of server-sent events. An event says what to read again; it is not the data. Subscribe, then read, and after every reconnect and every `resync` read everything that you show again: what happened in between is not repeated.

## Write

`POST /commands` with a `request_id` that you make up:

```json
{"request_id": "my-client-7f3a", "type": "input.submit", "conversation_id": "…",
 "payload": {"text": "Run the tests", "mode": "follow_up"}}
```

- `follow_up` is the next turn; `steer` reaches the turn that is running. For the Resident add `resident_epoch` from its conversation.
- `conversation.create` begins a conversation, `conversation.stop` stops one, `reminder.done` answers a reminder. The payloads are in `internal/localapi`.
- The receipt says that the message was admitted, not that it was answered. `GET /commands/{request_id}` returns it again.
- `POST /conversations/{id}/seen` reports what the owner has seen, with the positions from `conversation.attention`.

## Rules that are easy to get wrong

Our own clients and Hearth broke most of these at first. The cost is a message sent twice or an answer that nobody sees.

**Sending**

1. Make one `request_id` per message and save it with the text before the first attempt. Repeat with the same id and the same payload: Stead admits it once.
2. A broken connection, a timeout or status `pending` means **unknown**, not failed. Say "not confirmed" and keep the text. Only a clear refusal of a message that cannot have arrived before may turn into "edit and send again".
3. A message moves only forward. An older answer that arrives late must not turn an accepted one back into a refused one.
4. `conversation.create` can also be `pending`. Its conversation exists only when the receipt is `settled`; until then keep the first message on your side.
5. Stop names the run that the owner saw (`expected_run_id`). It also drops the messages that wait, so say so before.

**Showing**

6. What you could not read is unknown. Without a connection do not show "working" or "all quiet" from before.
7. One read at a time for each thing. Drop an answer that belongs to an old connection, but not the request to read again.
8. A list has pages. Do not write "nothing waits" after the first one.
9. A tool call and its result can be on different pages. Join them by `call_id`. A page without rows can still have more behind it.
10. Newly loaded older messages must not move the text that the owner is reading.
11. Text from conversations is untrusted: no HTML, no remote images, and a link opens only on a click.

**Seen**

12. Report as seen only what was on the screen, to its end, in a window that is active and not covered. The mark counts on every device, and marking a newer answer also covers the older ones. Open the conversation at `attention.read_from`, so that the owner passes them.

## Try it on a separate Stead

Do not develop against your real conversations. `STEAD_ROOT` and `STEAD_HOME` point Stead at other folders, and a scripted model provider needs neither network nor account:

- [`tools/fakehost.sh`](https://github.com/nickspopov/hearth/blob/main/tools/fakehost.sh) in Hearth starts such a host from an installed Stead, with invented conversations: one at work, one that failed, a due reminder and a Resident.
- `tests/acceptance/fake_provider.py` is the provider of our own tests.

Before you connect the client to your real Stead, try at least this:

- Stop the host while a message is on its way, start it again, repeat. The message must be there once.
- Stop the host while a conversation is open. The client must say that it cannot see it.
- Open a conversation with an unread answer above the first page. It must stay unread until you have reached it.
- Send from the Stead app while your client shows the same conversation.
