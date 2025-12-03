# Go URL Shortener

Um encurtador de URLs simples, rápido e eficiente construído com **Go (Golang)**. Este projeto foi desenvolvido para explorar a criação de APIs RESTful, concorrência com Goroutines/Mutex e manipulação de dados em memória.

![Go Version](https://img.shields.io/badge/go-1.21%2B-blue)
![License](https://img.shields.io/badge/license-MIT-green)

## 🚀 Funcionalidades

- **Encurtamento de URL**: Recebe uma URL longa e devolve uma URL curta.
- **Redirecionamento**: Redireciona automaticamente quem acessa a URL curta para a original.
- **Thread-Safe**: Utiliza `sync.RWMutex` para garantir integridade dos dados em ambiente concorrente.
- **Armazenamento em Memória**: Foco em performance (v0.1).

## 🛠️ Tecnologias

- **Linguagem**: Go (Golang)
- **Biblioteca Padrão**: `net/http`, `encoding/json`, `sync`

## 📦 Como Rodar

### Pré-requisitos
- Tenha o [Go instalado](https://go.dev/dl/) na sua máquina.

### Passo a passo

1. Clone o repositório:
   ```bash
   git clone [https://github.com/SEU_USUARIO/go-url-shortener.git](https://github.com/SEU_USUARIO/go-url-shortener.git)
   cd go-url-shortener
