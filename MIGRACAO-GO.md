# Migração do backend NoteDiscovery (Python/FastAPI) → Go

> Base analisada: `gamosoft/NoteDiscovery@main` (clone em `/tmp/opencode/notediscovery`).
> Objetivo: trocar o backend mantendo o frontend intacto e o menor esforço possível.

---

## 1. Resumo executivo

**Forma mais eficiente: reescrever o backend como uma "casca HTTP fina" em Go, preservando o contrato REST atual, e não traduzir linha por linha.**

O projeto tem uma característica que torna isso barato:

- **Não existe banco de dados.** O estado é o vault de arquivos `.md` + `_attachments` + um único `.share-tokens.json`.
- **Não existe renderização no servidor.** O markdown é renderizado no navegador (marked.js + DOMPurify). O "export/share" gera HTML que também renderiza no browser.
- **O acoplamento é só a API REST.** O frontend (`frontend/app.js`, 9.585 linhas) conversa com 41 rotas JSON; o `mcp_server/` é um cliente HTTP puro (só stdlib).
- **As dependências Python têm equivalente direto em Go:** bcrypt, YAML, zip, sessão assinada, normalização Unicode.

Resultado esperado: **~2.000–2.700 linhas de Go**, **1 binário**, **10–15 dias** de trabalho de um dev, com o frontend e os dados existentes funcionando sem migração.

O que **não** se reescreve:

| Componente | Ação |
|---|---|
| `frontend/` (HTML/CSS/JS, Alpine, marked, MathJax, vis-network) | **Intocado** |
| `themes/`, `locales/` | **Intocados** (lidos do disco, com fallback embutido no binário) |
| `mcp_server/` (Python, stdlib, fala HTTP) | **Intocado** — roda como processo/container separado apontando para a API Go |
| `data/` do usuário, `.share-tokens.json` | **Intocados** (mesmos caminhos e formato) |
| `plugins/` | **Removido** (única parte realmente presa ao Python) |

Alternativas descartadas:

| Alternativa | Por que não |
|---|---|
| Traduzir arquivo por arquivo (main.py → handlers, utils → utils…) | Reproduz complexidade (cache em 3 camadas, lock, hooks) que existe só para compensar Python. |
| Strangler com proxy Python para rotas faltantes | A API é pequena; rodar dois runtimes não economiza tempo real e dobra ops. |
| Embutir CPython (`gopy`, subprocess) | Ganha nada em performance e mantém o deploy pesado. |
| Go só para busca + Python para o resto | Dois processos, dois caches, nenhum ganho. |
| Colocar SQLite/ORM | O original não tem banco. Seria trabalho novo, não migração. |

---

## 2. Diagnóstico (por que o custo é baixo)

Tamanho do backend Python:

| Arquivo | Linhas | Papel | Precisa de Go? |
|---|---:|---|---|
| `main.py` | 2.605 | rotas, auth, config, estáticos, share | Sim (núcleo) |
| `utils.py` | 1.605 | FS, paths, tags, frontmatter, templates | Sim (núcleo) |
| `note_index.py` | 1.043 | índice em memória (notas/tags/links/busca) | Sim, **simplificado** |
| `export.py` | 879 | HTML de export/share (template + base64) | Sim, cópia quase literal |
| `share.py` | 495 | tokens em `.share-tokens.json` | Sim, porte direto |
| `plugins.py` | 434 | carrega `.py` via importlib + APIRouter | **Não** |
| `broken_links.py` | 207 | relatório opcional de links quebrados | Opcional/stub |
| `themes.py` | 100 | lê CSS/metadados | Sim, trivial |
| `mcp_http.py` | 105 | monta `/mcp` usando pacote Python | **Não** |
| **Total** | **7.475** | | **~4.500 relevantes** |

Dependências (`requirements.txt`) e substituto em Go:

| Python | Go |
|---|---|
| fastapi/uvicorn | `net/http` (Go 1.22+ `ServeMux` com `{path...}`) ou `chi` |
| pydantic | structs + `encoding/json` |
| markdown | **não precisa** (render é no browser) |
| pyyaml | `gopkg.in/yaml.v3` |
| aiofiles | `os.ReadFile`/`os.WriteFile` |
| bcrypt | `golang.org/x/crypto/bcrypt` (mesmos hashes `$2b$`) |
| itsdangerous (sessão) | cookie HMAC próprio (`crypto/hmac`) — formato novo é aceitável |
| slowapi (rate limit) | **remover** (só modo demo) |
| unicodedata (busca sem acento) | `golang.org/x/text/unicode/norm` + `strings.ToLower` |
| zipfile | `archive/zip` (stdlib) |
| `scripts/vendor_assets.py` | assets vendorizados + `go:embed` |

---

## 3. Lista de funcionalidades: manter / simplificar / remover

Legenda de esforço: **S** ≤ 2 h · **M** ~½ dia · **L** 1–2 dias.

### 3.1 MANTER (o frontend depende diretamente)

| # | Funcionalidade | Endpoints | Usado pelo frontend? | Esforço |
|---|---|---|---|---|
| 1 | Servir SPA, estáticos, PWA, manifest, service worker, catch-all `/folder/note` | `GET /static/*`, `/manifest.json`, `/sw.js`, `GET /{full_path}` | Sim | S |
| 2 | Injeção de `__APP_NAME__`, `__APP_VERSION__`, `__DEFAULT_THEME__` + ETag/no-cache | (nas páginas) | Sim | S |
| 3 | Config da UI | `GET /api/config` | Sim | S |
| 4 | Temas (lista + CSS) | `GET /api/themes`, `/api/themes/{id}` | Sim | S |
| 5 | Idiomas | `GET /api/locales`, `/api/locales/{code}` | Sim | S |
| 6 | Listar notas + pastas (com `limit/offset/folder/recursive`) | `GET /api/notes` | Sim | M |
| 7 | Ler nota (conteúdo, `hash`, `frontmatter`, `metadata`, `backlinks`) | `GET /api/notes/{path}` | Sim | L |
| 8 | Criar/atualizar nota com conflito otimista (`base_hash` → 409) | `POST /api/notes/{path}` | Sim (autosave) | M |
| 9 | Anexar à nota (`add_timestamp`) | `PATCH /api/notes/{path}` | Sim | S |
| 10 | Apagar nota (e revogar share) | `DELETE /api/notes/{path}` | Sim | S |
| 11 | Mover/renomear nota (token de share acompanha) | `POST /api/notes/move` | Sim (drag & drop) | M |
| 12 | Substituir texto exato | `POST /api/notes/replace` | Não (API/MCP) | S |
| 13 | Pastas: criar, mover, renomear, apagar (`require_empty`) | `POST /api/folders`, `/move`, `/rename`, `DELETE /api/folders/{path}` | Sim | M |
| 14 | Mídia: servir, sobrescrever `drawing-*.png`, upload multipart, mover | `GET/PUT /api/media/{path}`, `POST /api/upload-media`, `/api/media/move` | Sim | L |
| 15 | Busca full-text sem acento/caixa, com snippets `<mark>` e paginação | `GET /api/search` | Sim | M |
| 16 | Tags: contagem, por tag, por várias tags (all/any) | `GET /api/tags`, `/api/tags/{tag}`, `/api/tags-match` | Sim (2 primeiros) | M |
| 17 | Templates: listar, ler, criar nota com placeholders (inclui `strftime`) | `GET /api/templates`, `/{name}`, `POST /api/templates/create-note` | Sim | M |
| 18 | Grafo de links (wikilink + markdown, filtro de pastas `_*`) | `GET /api/graph` | Sim | M |
| 19 | Compartilhamento: criar/status/revogar/listar/checar slug + página pública | `POST/GET/DELETE /api/share/{path}`, `/api/share-slug`, `/api/shared-notes`, `GET /share/{token}` | Sim | L |
| 20 | Export HTML (download e preview de impressão) | `GET /api/export/{path}` | Sim | M |
| 21 | Download zip (vault/pasta) | `GET /api/archive` | Sim (link) | M |
| 22 | Estatísticas para dashboards | `GET /api/stats` | Não (Homepage etc.) | S |
| 23 | Healthcheck | `GET /health` | Não | S |
| 24 | Autenticação por senha (bcrypt), sessão em cookie, API key (`Bearer`/`X-API-Key`), `/login`, `/logout` | `GET/POST /login`, `POST /logout` | Sim (página/login) | M |
| 25 | CORS, gzip, limites de upload, validação anti path-traversal | middleware | Sim (indireto) | S |
| 26 | Compatibilidade de conflito de nome por caixa (Windows/macOS) | em save/create | Sim | M |

### 3.2 MANTER SIMPLIFICADO (mesmo comportamento observável, menos código)

| Funcionalidade | Como simplificar | Ganho |
|---|---|---|
| Índice em memória (`note_index.py`) | Um único `Vault` com `sync.RWMutex`: `map[path]Note`, `map[tag][]path`, `map[path][]link`, termos de busca. Rebuild por fingerprint de mtime; sem cache de 3 níveis, sem short-circuit, sem lazy build. | −600 linhas |
| Busca | Candidatos via map de termos (ou varredura direta, que em Go é rápida); snippet e folding iguais. | M → S |
| `primed cache`/scan a cada request | `GET /api/notes` usa o índice; invalidação por mtime/fsnotify opcional. | −150 |
| Frontmatter | `yaml.v3` + normalização de `tags` (inline, lista, string) — em vez do parser manual + heurísticas. **Cuidado:** a saída JSON precisa ser idêntica (datas como string, listas, tags únicas). | −250 |
| `reportBrokenLinks` | Aceitar o parâmetro e responder `brokenLinksIn: []` no MVP; implementar depois (o frontend nunca envia). | −200 |
| `/api/index/stats` | Remover (frontend não usa). | −20 |
| Rate limiting | Remover; se houver demo público, middleware simples de IP. | −60 |
| Estatísticas de nota | O cálculo é **client-side**; `/api/plugins` só precisa anunciar `note_stats` habilitado. | −300 (plugin) |
| Export | Reutilizar o template HTML atual, mas servir CSS/assets via `/static` (ou embutir); nada de Markdown no servidor. | M |
| Sessão | Cookie `HttpOnly` assinado por HMAC com payload mínimo (`authenticated`, exp). Compatibilidade com cookies antigos não é necessária. | S |

### 3.3 REMOVER (com o efeito no frontend)

| Remover | O que era | Efeito no frontend | Ajuste |
|---|---|---|---|
| **Sistema de plugins** (`plugins.py`, hooks `on_note_*`, `on_search`, `on_app_startup`, rotas por plugin) | Carrega `.py` com `importlib`, monta `APIRouter` | App continua igual; só o painel "Stats" depende de `/api/plugins` | `GET /api/plugins` passa a devolver lista estática com `{id:"note_stats", enabled:true}` |
| `POST /api/plugins/{name}/toggle` | Liga/desliga plugin | Nenhum uso | — |
| `/mcp` (Streamable HTTP) | MCP dentro do processo Python | Frontend não usa | Manter o `mcp_server/` Python (stdio/container) apontando para a API Go; ou adicionar `mcp-go` na fase 3 |
| `DEMO_MODE` + slowapi | Rate limit e bloqueios de demo | Só afeta deploy de demo | `config.demoMode=false` fixo; se necessário, recriar depois |
| Swagger UI em `/api` | Docs interativas | Nada | Servir `documentation/API.md` ou omitir |
| `PLUGINS_DIR`, `plugin_manager` na config | diretório de plugins | Nada | Ignorar variável |
| `aiofiles`, `colorama`, `itsdangerous` | detalhes de runtime | Nada | — |
| `note_index.stats()` / `index/stats` | observabilidade interna | Nada | — |

> **Nada no frontend precisa ser editado para a migração.** As únicas "exclusões" são as acima, e todas mantêm a API que o `app.js` chama. Se quiser reduzir ainda mais o escopo, veja os cortes opcionais em §8.

### 3.4 NÃO MIGRAR (fora do Go)

| Item | Motivo |
|---|---|
| `frontend/**` | É o cliente; contrato preservado |
| `themes/*.css`, `locales/*.json` | Conteúdo; ler do disco com fallback `go:embed` |
| `mcp_server/**` (2.029 linhas) | Só usa `urllib`, fala a REST API; funciona sem alteração |
| `documentation/**`, `docs/**` | Documentação |
| `plugins/contrib/**` | Só faz sentido com o sistema de plugins (removido) |
| `scripts/vendor_assets.py` | Substituído por vendorização + `go:embed` |
| `run.py`, `pyproject.toml`, `requirements.txt` | Substituídos por `main.go`/`go.mod` |

---

## 4. Arquitetura Go proposta

```
cmd/notediscovery/main.go      # flags/env, config, servidor, shutdown
internal/config/               # config.yaml + env (mesmos nomes/prioridades)
internal/vault/                # paths, scan, notas, pastas, mídia, tags, frontmatter
internal/index/                # índice + busca + links/backlinks + grafo
internal/httpapi/              # rotas, middlewares, erros JSON, auth
internal/share/                # tokens (.share-tokens.json) + slug
internal/export/               # template HTML, base64 de imagens, zip
web/                           # frontend/, themes/, locales/ embutidos (embed.FS)
data/                          # vault do usuário (volume)
```

Pontos de arquitetura:

1. **Um `App` struct** com `config`, `vault`, `index`, `share`, `pluginsStub`; handlers como métodos (equivalente ao `Depends`).
2. **Um `Vault` com `RWMutex`** em vez de caches + locks espalhados; toda escrita atualiza o índice na mesma transação lógica (arquivo → índice).
3. **`http.ServeMux`** (Go ≥ 1.22) resolve `{path...}`, `/api/notes/move` vs `/api/notes/{path...}` e `/api/share-slug` vs `/api/share/{path...}` por especificidade. Sem router externo.
4. **`go:embed`** para `frontend/`, `themes/`, `locales/`, `VERSION`; se o arquivo existir no disco (volume), o disco vence — mantém customização atual.
5. **`config.yaml` e variáveis de ambiente idênticas** (`APP_NAME`, `PORT`, `NOTES_DIR`, `DEFAULT_THEME`, `AUTOSAVE_DELAY_MS`, `SHARE_PUBLIC_ORIGIN`, `AUTHENTICATION_*`, `UPLOAD_MAX_*`, `ARCHIVE_MAX_FOLDER_MB`).
6. **`VERSION`** continua sendo a fonte da versão (usado nos `?v=` dos assets).

Docker final: build multi-stage, `CGO_ENABLED=0`, imagem distroless/scratch, `EXPOSE 8000`, volume `/app/data` — usuários atuais só trocam a imagem.

---

## 5. Ordem de implementação (o que fazer primeiro)

Ordem escolhida pela **dependência real do frontend no boot**, para permitir testar a UI cedo:

### Fase 0 — Esqueleto (1–2 dias)
- [ ] `go.mod`, config + env, logging, graceful shutdown
- [ ] `go:embed` de `frontend/`, `themes/`, `locales/`, `VERSION`
- [ ] estáticos, `/manifest.json`, `/sw.js`, catch-all SPA, ETag, gzip, CORS
- [ ] `/api/config`, `/health`
- [ ] auth (bcrypt + cookie HMAC + API key) e `/login`

**Critério:** abrir `http://localhost:8000`, ver a UI carregar e o login funcionar (com `AUTHENTICATION_ENABLED=true`).

### Fase 1 — CRUD do vault (3–4 dias)
- [ ] scan/list (`GET /api/notes`), leitura com `hash`/`frontmatter`/`metadata`
- [ ] save com `base_hash` (409), append, delete, move, replace
- [ ] pastas (create/move/rename/delete), conflito por caixa
- [ ] mídia (GET/PUT/upload/move), limites de tamanho, `drawing-*.png`
- [ ] validação anti path-traversal em todos os pontos

**Critério:** criar/editar/apagar/arrastar notas e subir imagens pela UI.

### Fase 2 — Descoberta (2–3 dias)
- [ ] índice único + tags + frontmatter + links
- [ ] `GET /api/tags*`, backlinks
- [ ] busca com folding NFD e snippets
- [ ] `GET /api/graph`
- [ ] `/api/stats`

**Critério:** busca, filtro por tag, backlinks e grafo idênticos.

### Fase 3 — Extras (2–3 dias)
- [ ] templates + placeholders (`strftime` via `github.com/ncruces/go-strftime` ou tabela própria)
- [ ] share (tokens, slug, página pública)
- [ ] export HTML + archive zip
- [ ] `/api/plugins` estático (habilita painel de stats)
- [ ] (opcional) `/mcp` em Go, ou manter Python

**Critério:** share/print/zip funcionando com links antigos preservados.

### Fase 4 — Paridade e entrega (2–3 dias)
- [ ] suíte de contrato (ver §6), Playwright nos fluxos principais
- [ ] rodar Python e Go na mesma pasta `data/` em paralelo
- [ ] Docker, release, README de migração

---

## 6. Como garantir paridade barato (o truque que mais economiza)

O maior risco não é escrever Go, é **divergir em detalhes** (ordem de campos, ISO de datas, snippet, hash, frontmatter). Três mecanismos:

1. **Testes "golden" com o Python como oráculo**
   - Criar um vault de fixtures em `testdata/vault/` (notas com frontmatter, wikilinks, mídia, pastas `_templates`).
   - Script que sobe o app Python e grava as respostas de cada endpoint em `testdata/golden/*.json`.
   - Testes Go comparam o JSON normalizado (ignorando `modified`, `hash`, `created`).
2. **Execução dupla (dual-run)**
   - Python em `:8000`, Go em `:8001`, ambos com o mesmo `NOTES_DIR` (cópia descartável).
   - `app.js` aponta para um ou outro; QA manual + script `curl` diferencial.
3. **Playwright nos 10 fluxos críticos**
   - boot/lista, abrir nota, editar + autosave + conflito, criar pasta/nota, mover, busca, tag, grafo, upload, share/print/zip.

Contratos que **precisam** ser idênticos:

- Chaves e tipos JSON (inclusive `pagination`, `frontmatter`, `backlinks`, `metadata`).
- `hash` = SHA-256 do conteúdo com `\r\n`/`\r` normalizados para `\n`.
- Tags: minúsculas, únicas, ordenadas (como `parse_tags`).
- `modified`: ISO-8601 UTC.
- Busca: folding NFD sem acentos, `mark` com classe `search-highlight`, contexto de ~15 chars, `...` nas bordas.
- `_attachments/{nome}-{YYYYmmddHHMMSS}.{ext}` e `drawing-{YYYYmmddHHMMSS}.png`.
- `.share-tokens.json`: mesmo caminho e mesmas chaves (`path`, `theme`, `created`, `slug`) → links existentes continuam válidos.
- Página pública `/share/{token}`: CSS do tema, imagens em base64, wikilinks decorativos.

---

## 7. Decisões e recomendações

| Decisão | Recomendação | Por quê |
|---|---|---|
| Plugins | **Remover** e manter `/api/plugins` estático | É a única dependência real de Python; painel de stats é client-side |
| MCP | **Manter o Python** (`mcp_server/`) apontando para a API Go; Go nativo só se precisar de um binário único | Custo zero hoje; o cliente MCP só fala HTTP |
| Busca | Índice em memória simples (não FTS externa) | Vault típico < 10k notas; Go varre rápido e mantém semântica exata |
| Export/Share | **Manter** | São features visíveis e o template atual pode ser reaproveitado (~250 linhas Go) |
| Auth | Manter bcrypt + cookie novo + API key | Compatível com senhas existentes (`config.yaml`/env) |
| Banco | **Não introduzir** | Fora do escopo; arquivos são o produto |
| API docs | Opcional (estático) | Swagger não é usado em runtime |

---

## 8. Cortes opcionais (se quiser reduzir ainda mais)

Ordenados por economia real de migração (backend + testes):

| Corte | Economia Python | Custo Go evitado | Impacto no frontend |
|---|---:|---:|---|
| Export HTML + Share + Archive (juntos) | ~1.400 linhas | ~350 linhas | Remover botões: export/print, compartilhar, download zip |
| Templates | ~200 | ~100 | Remover "New from template" |
| Drawing editor (`PUT /api/media`, upload sibling) | ~60 | ~60 | Remover "New drawing" |
| `reportBrokenLinks` (já simplificado) | ~200 | ~50 | Nenhum |
| `/api/tags-match`, `/api/notes/replace` | ~80 | ~40 | Nenhum (só API/MCP) |
| Demo mode | ~60 | ~40 | Remover botões de doação/limites |

> Mesmo no cenário mais agressivo (manter só notas/pastas/mídia/busca/tags/grafo), o contrato do frontend continua válido — você só remove da UI os recursos correspondentes.

---

## 9. Estimativa

| Fase | Dias (1 dev sênior) | Linhas Go (aprox.) |
|---|---:|---:|
| 0 — esqueleto/estáticos/auth | 1–2 | 400 |
| 1 — vault CRUD | 3–4 | 700 |
| 2 — índice/busca/tags/grafo | 2–3 | 500 |
| 3 — templates/share/export/zip | 2–3 | 500 |
| 4 — paridade/testes/docker | 2–3 | 200 |
| **Total** | **10–15 dias** | **~2.300** |

Riscos principais e mitigação:

| Risco | Mitigação |
|---|---|
| Divergência sutil de JSON | testes golden + Playwright |
| Conflito de nomes por caixa (Windows/WSL) | implementar `_matching_child` no `vault` desde a fase 1 |
| Busca sem acento | `x/text/unicode/norm` NFD + casefold; testar com pt-BR |
| Frontmatter malformado | `yaml.v3` com fallback por campo (não derrubar a nota) |
| Tokens de share antigos | manter arquivo/formato; nunca migrar dados |
| Service worker com cache velho | manter `?v=__APP_VERSION__` e ETag |
| `fsnotify` em rede/WSL | usar fingerprint de mtime (como o original) em vez de watcher |
