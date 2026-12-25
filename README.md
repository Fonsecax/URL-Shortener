# URL Shortener (Go)

[![CI](https://github.com/Fonsecax/URL-Shortener/actions/workflows/ci.yml/badge.svg)](https://github.com/Fonsecax/URL-Shortener/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![License](https://img.shields.io/badge/license-MIT-green)

Encurtador de URLs em Go com persistência em SQLite, códigos em Base62, **aliases personalizados**, **expiração (TTL)**, **links de uso único**, **QR code**, redirecionamento **301** e contagem de cliques.

## Endpoints

| Método | Rota | Descrição |
|---|---|---|
| `GET` | `/` | Landing page (formulário para encurtar) |
| `POST` | `/api/links` | Cria um link curto (ver opções abaixo) |
| `GET` | `/{code}` | Redireciona (301) para a URL original e incrementa o contador |
| `GET` | `/api/links/{code}` | Retorna estatísticas do link |
| `GET` | `/qr/{code}` | Retorna o QR code (PNG) do link curto |
| `POST` | `/api/qr` | Gera QR code (PNG) para texto livre: `{"text": "..."}` (até 1024 chars) |
| `GET` | `/healthz` | Health check |

Criar um link:

```bash
curl -X POST https://shorturl.fonsecax.dev/api/links \
  -H "Content-Type: application/json" \
  -d '{"url": "https://example.com/artigo"}'
```

Resposta:

```json
{
  "code": "aB3xY9z",
  "url": "https://example.com/artigo",
  "short_url": "https://shorturl.fonsecax.dev/aB3xY9z",
  "qr_url": "https://shorturl.fonsecax.dev/qr/aB3xY9z",
  "clicks": 0,
  "created_at": "2026-12-19T20:00:00Z"
}
```

### Opções no `POST /api/links`

| Campo | Tipo | Descrição |
|---|---|---|
| `url` | string | URL destino (obrigatório, `http`/`https`) |
| `alias` | string | Código personalizado (3–32 chars: letras, números, `-`, `_`). Conflito retorna `409`. |
| `expires_in` | string | Expira em uma duração: `1h`, `24h`, `7d`… |
| `expires_at` | string | Expira em um instante RFC3339 (ex.: `2026-12-31T23:59:59Z`) |
| `one_time` | bool | Link de uso único (expira após o 1º clique) |
| `max_clicks` | int | Limite de cliques (substituído por `one_time` se ambos forem enviados) |

Exemplos:

```bash
# Alias personalizado
curl -X POST https://shorturl.fonsecax.dev/api/links -H "Content-Type: application/json" \
  -d '{"url":"https://example.com","alias":"meu-link"}'

# Expira em 24h + uso único
curl -X POST https://shorturl.fonsecax.dev/api/links -H "Content-Type: application/json" \
  -d '{"url":"https://example.com","expires_in":"24h","one_time":true}'
```

Links expirados ou com limite de cliques atingido respondem **`410 Gone`**.

## Como rodar

Pré-requisito: Go 1.27+ (o `go.mod` define a versão usada no CI).

```bash
go run ./cmd/server
```

Variáveis de ambiente:

| Variável | Padrão | Descrição |
|---|---|---|
| `PORT` | `8080` | Porta HTTP |
| `DB_PATH` | `shortener.db` | Caminho do arquivo SQLite |
| `BASE_URL` | `http://localhost:<PORT>` | Base usada para montar o `short_url` |
| `TRUST_PROXY` | `false` | Habilita leitura de `X-Forwarded-For`/`X-Real-IP`. Ligue **somente** quando o serviço estiver atrás de um reverse proxy de confiança (ex.: Traefik, nginx). |

## Testes

```bash
go test -race ./...
```

Os testes cobrem o repositório SQLite, criação/redirecionamento via `httptest`, validação de URL, 404, rate limit e redirecionamentos concorrentes.

## Decisões de projeto

- **SQLite via `modernc.org/sqlite`**: driver puro Go, sem CGO, o que simplifica o build e o container.
- **301 em vez de 302**: o mapeamento código → URL é permanente; o navegador pode cachear o redirecionamento.
- **WAL + uma conexão de escrita**: evita `database is locked` sob concorrência e mantém o comportamento previsível.
- **Rate limit em memória**: 10 criações por minuto por IP. Simples de operar e suficiente para uma instância única.
- **Códigos aleatórios em Base62**: 7 caracteres via `crypto/rand`, com retry em caso de colisão.

## Docker

```bash
# Direto (sem compose, porta exposta em localhost)
docker build -t url-shortener .
docker run --rm -p 127.0.0.1:8080:8080 -v url-shortener-data:/app/data url-shortener

# Em produção (docker compose + Traefik):
docker compose up -d --build
```

O `docker-compose.yml` sobe o app na rede interna `proxy` com labels do **Traefik** (HTTPS automático via Let's Encrypt **DNS-01/Cloudflare**) e expõe `shorturl.fonsecax.dev`. O banco fica no volume `shortener-data` (persistente). A configuração de referência do Traefik está em [`deploy/traefik/`](deploy/traefik/).

## Segurança

- **Sem SQL injection**: toda entrada de usuário (`url` e `code`) é passada como parâmetro *bound* (`?`) — nunca concatenada no SQL.
- **Validação de URL**: aceita apenas `http`/`https` com host; rejeita `javascript:`, `ftp:`, URLs com credenciais embutidas (`user:pass@host`) e control chars.
- **Rate limit**: 10 criações por minuto por IP (mapa com limpeza periódica, sem crescimento ilimitado).
- **Corpo da requisição limitado** a 4 KiB e campos desconhecidos rejeitados.
- **Timeouts de servidor** (`ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout`, `IdleTimeout`, `MaxHeaderBytes`) contra slowloris e conexões lentas.
- **Container não-root** (`uid 10001`).
- **CI** roda `go vet`, `govulncheck` (scan de vulnerabilidades) e `go test -race`.

## Estrutura

```text
.
├── cmd/server/            # main: configuração, servidor e shutdown gracioso
├── internal/httpapi/      # rotas, handlers, rate limit, testes HTTP e assets (landing page)
├── internal/shortener/    # validação de URL e geração de códigos
├── internal/store/        # repositório SQLite
├── deploy/traefik/        # config de referência do reverse proxy (Traefik)
├── Dockerfile
└── Makefile
```
