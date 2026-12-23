# Boards

A board is an interactive view that the agent builds: beside a chat, or as a named dashboard on the Board page.

## Live boards

Ask the agent to build a dashboard. In its Python tool, for example:

```python
stead.board.source.create(name="disk", refresh=30, python="""
import json, shutil
space = shutil.disk_usage('.')
print(json.dumps({'free': space.free // 2**30}))
""")
stead.board.write(name="system", title="System", sources={"disk": "disk"},
                  html="<h1>{{ disk.free }} GiB free</h1>")
stead.board.write(source="disk", html="<p>Free: {{ free }} GiB</p>")
```

The first view lives in `boards/system/` in the agent home. The second stays in the conversation, with no project directory. Both use `sources/disk/source.json`. One visible subscriber is enough to drive refreshes, and opening another shares the cached result. Set `refresh=0` to load once, then refresh manually. Each source keeps its last successful result on a failed run. For a one-off feed, pass an inline `source={"python": code, "refresh": 5}` instead of a name.

HTML runs in a network-isolated frame. Use `SteadBoard.onData(fn)` for custom updates. To push data instead of pulling it, write a board with `data` and no sources, then call `stead.board.publish(data=..., revision=...)` with the revision from the write. Add `name` for a named board. Publishing does not replace the view or reset UI state.

**Source scripts are trusted local programs, not sandboxed HTML.** Only use code you trust to run with your permissions. A command runs as an argument list, without an implicit shell. Keep sources read-only and keep secrets out of their output: JSON is cached locally and sent to the view. Each run defaults to a 10-second timeout and may return up to 256 KiB.

## Files in a board

A board can work with the UTF-8 text files of one folder if you allow it, and also show its pictures, videos and sound if you allow that too. The agent writes the board and asks:

```python
stead.board.request_files(name="notes", folder="/path/to/notes", mode="read-write",
                          media=True, reason="Edit your notes from this board.")
```

`media=True` asks for pictures, video and audio as well; without it the access is for text files only.

The request appears above the board, outside its frame. **Review…** shows the exact folder, the access and the agent's reason; only you can allow it, in the desktop app or the signed-in web page. Afterwards the folder's name stays beside the board's title: select it to revoke the access. Another folder or a wider access needs a new approval, and media counts as wider: a board that you allowed text files gets no pictures or videos until you allow a new request, whose dialog says so. If such a board tries to use media, the request appears above it by itself. After **Don't allow** the board cannot bring it back; it can appear again after the agent asked for something else and you allowed that.

**What you allow.** Any code in this board can read the text files in that folder and its subfolders and, with `read-write`, change, rename and delete them, without asking again. With media it can also read pictures, video and audio and, with `read-write`, add new pictures. The text calls take any file whose content is text, whatever its name: an SVG picture, for example, counts as text too. The access belongs to this one board. It stays when the agent rewrites the board and ends when you revoke it or the board is cleared or deleted. Stead keeps no backup or older version of the files. The board still has no network, but what it reads can reach the agent and its model provider, and can leave in a link you open from the board. The access limits the board's code, not the agent: the agent's own tools already run with your permissions.

**What stays out of reach.** Everything outside the folder, names that start with a dot (`.env`, `.git`) and symlinks, including those that stay inside. A hard link is an ordinary file here, whatever else it is linked to. A list shows the names, sizes and times of all other files, also of those that are not text. Stead refuses the filesystem root, your home directory or a folder that contains it, macOS's `/System`, hidden folders, and any folder inside or around the data of this Stead installation. If another folder takes the place of the granted one, the access stops and needs a new approval; the same holds when a named board's directory is replaced. Deleting a named board means deleting its directory or its `board.json`; a board that lost only its `index.html` keeps the access, and you can still revoke it. The board's code sees only paths relative to the folder.

In the board, every method of `SteadBoard.files` returns a promise:

| Call | Result |
|---|---|
| `list(folder = "", {recursive})` | `{entries: [{path, type, size, modified}], truncated}`; `type` is `file` or `folder` |
| `read(path)` | `{path, text, version}` |
| `search(query)` | `{matches: [{path, terms, lines: [{line, text}], moreLines}], moreFiles, truncated}`; several words or `"a phrase"`, as in memory search |
| `write(path, text, version)` | `{path, version}`; replaces an existing file in one step and keeps its permission bits, but not ACLs, extended attributes such as Finder tags, or hard links |
| `create(path, text)` | `{path, version}`; never overwrites, and makes missing folders |
| `rename(from, to, version)` | `{path, version}`; never overwrites |
| `remove(path, version)` | `{path}` |
| `readMedia(path)` | `{path, blob}`; a picture, video or audio file as a `Blob` with its type, told by the file extension |
| `createPicture(path, blob)` | `{path}`; a new picture, for example a pasted screenshot; never overwrites, and makes missing folders |

Pass the `version` you got from `read` or the last change. If the text has changed since, the call fails with `conflict` and nothing is written. Another program that saves in the instant between this check and the change can still lose its text. `create` and `rename` never overwrite a file that has the new name. The disk must support this, as APFS and ext4 do; elsewhere they fail with `unavailable`. After a crash during a change, a hidden `.stead-….tmp` file can stay in the folder. A failed call rejects with an `Error` whose `code` is `no_access`, `read_only`, `stale` (the board was rewritten), `invalid` (with the reason, for example a hidden name or a symlink), `not_found`, `exists`, `conflict`, `too_large`, `not_text`, `not_media` (the name is not that of a picture, video or audio file), `text_only` (you allowed text files only), `rate_limited` or `unavailable`.

Limits: 1 MiB per file, 2,000 entries per list, 50 files and 16 words per search, and 60 calls at once per board, then 10 a second; a search counts as five. A search leaves out files over 256 KiB and those that are not text, and reads at most 64 MiB. Media: 50 MiB per picture, 500 MiB per video or audio file, 20 MiB per new picture; two files at a time in each view of a board, the others wait.

Show media with an object URL, the only address besides `data:` that a board may load, and only in `<img>`, `<video>` and `<audio>`:

```js
const { blob } = await SteadBoard.files.readMedia("trip/lake.mp4");
video.src = URL.createObjectURL(blob);
// when it is no longer shown:
const url = video.src;
video.removeAttribute("src"); video.load();
URL.revokeObjectURL(url);
```

The whole file is in the memory of the app or browser, so seeking works at once, and it stays there until the board has called `URL.revokeObjectURL` and dropped the `Blob`, or its document has gone away; the browser frees it when it next collects garbage. In the desktop app that can take longer than a minute after a board that still showed a video was replaced, and several such files can add up; a board that frees its videos itself avoids most of this. If you revoke the access while a file is on its way, the transfer ends and the call fails; the parts of the file that the board has already received, like everything it read before, cannot be taken back. While a large video loads and plays, the browser needs more than the size of the file: 1.3 to 1.5 GB in all for one of 490 MiB in our measurements. Load a large video when it is asked for, not with the page. A phone or tablet does not say how much memory it has: on a device with touch only, a file over 100 MiB fails with `too_large`. Which formats play is up to the browser; H.264 in `.mp4` and `.mov` plays in the desktop app and in Chrome. **Dropping files on a board does not work in the desktop app**: the window gives them to the chat, and the board gets no `drop` event. Use paste or `<input type="file">` there. In a browser the board gets the drop.

**Show text from a file with `textContent`, never as HTML.** HTML in a file can carry a script, which would run in the board with the same access.
