# NoteDiscovery (noteclaw)

A Go port of the [NoteDiscovery](https://github.com/gamosoft/NoteDiscovery) backend. A beautiful, self-hosted, lightweight markdown note-taking app with a focus on simplicity, speed, and standard formats.

## Features (Ported)

- **Fast & Lightweight:** Rewritten in Go for lower memory usage and faster startup.
- **Pure Markdown:** Notes are stored as plain `.md` files in a standard folder structure.
- **Wikilinks & Backlinks:** Obsidian-style `[[link]]` support with automatic backlink discovery.
- **Media Support:** Drag & drop images, audio, video, PDF, CSV/TSV and SQLite databases, with a built-in sortable, editable data table viewer.
- **Search:** Full-text search with highlighting and accent-insensitive matching.
- **Theming:** Multiple built-in themes (Light, Dark, Dracula, Nord, etc.).
- **Standalone Export:** Export notes as single HTML files with embedded images.
- **Public Sharing:** Share notes via public URLs with custom slugs and themes.
- **Templates:** Create new notes from customizable templates.
- **PWA Support:** Installable as a desktop or mobile app.

## Quick Start

### Using Docker

```bash
docker run -d \
  -p 8000:8000 \
  -v $(pwd)/notes:/data \
  --name noteclaw \
  gamosoft/noteclaw
```

### From Binary

1. Download the latest release for your platform.
2. Run the binary: `./noteclaw`
3. Open `http://localhost:8000` in your browser.

## Configuration

Configuration can be set via `config.yaml` or environment variables:

| Environment Variable | Description | Default |
|----------------------|-------------|---------|
| `PORT` | HTTP port | `8000` |
| `NOTES_DIR` | Directory to store notes | `./data` |
| `APP_NAME` | Name shown in the UI | `NoteDiscovery` |
| `AUTHENTICATION_ENABLED` | Enable password protection | `false` |
| `AUTHENTICATION_PASSWORD` | Login password | `admin` |
| `AUTHENTICATION_SECRET_KEY`| Secret for session signing | (random) |
| `DEFAULT_THEME` | Default UI theme | `light` |

## Development

- **Language:** Go 1.26+
- **Frontend:** Vanilla JS / CSS (embedded in binary)
- **Build:** `go build ./cmd/noteclaw`

## License

MIT
