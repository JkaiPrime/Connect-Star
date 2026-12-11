<div align="center">

# Tefway Atendimento

**Atendimento omnichannel · Gestão de chamados · Conhecimento · Operações**

[![Status](https://img.shields.io/badge/status-foundation-amber)](#status-do-projeto)
[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![React](https://img.shields.io/badge/React-19-20232A?logo=react)](https://react.dev/)
[![Elixir](https://img.shields.io/badge/Elixir-Phoenix-4B275F?logo=elixir)](https://www.phoenixframework.org/)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-17-4169E1?logo=postgresql&logoColor=white)](https://www.postgresql.org/)
[![License](https://img.shields.io/badge/upstream-Apache--2.0-blue)](LICENSE)

[Visão geral](#visão-geral) · [Arquitetura](#arquitetura) · [Stack](#stack-tecnológica) · [Execução](#execução-local) · [Roadmap](#roadmap)

</div>

---

## Visão geral

O **Tefway Atendimento** é uma iniciativa para centralizar o atendimento aos clientes e os fluxos operacionais da Tefway em uma plataforma única, self-hosted, baseada no projeto open source [OpenDesk](https://github.com/useopendesk/opendesk).

O chamado é a unidade central de trabalho: solicitações recebidas por diferentes canais devem ser encaminhadas ao departamento responsável, com histórico, responsáveis, prioridade, prazos e rastreabilidade. O objetivo é reduzir a fragmentação entre ferramentas e substituir gradualmente o atendimento legado, preservando a simplicidade operacional.

## Status do projeto

> **Foundation — importação inicial do upstream.** As capacidades nativas abaixo são documentadas pelo OpenDesk; sua configuração, segurança, tradução e funcionamento no ambiente Tefway ainda dependem de validação. Nenhuma integração Tefway específica deve ser considerada entregue nesta etapa.

| Capacidade | Situação inicial |
| --- | --- |
| Chamados, filas, equipes, notas internas e etiquetas | Nativo do upstream |
| E-mail, chat web e encaminhamento de chamados | Nativo; configuração pendente |
| Portal autenticado do cliente e central de ajuda | Nativo; validação pendente |
| Wiki privada e base de conhecimento pública | Nativo; validação de permissões pendente |
| SLA, automações, relatórios e CSAT | Nativo; configuração pendente |
| WhatsApp Business pela API oficial da Meta | Nativo; não configurado |
| WhatsApp por QR Code (WAHA ou Evolution API) | Planejado; provedor em avaliação |
| Identidade visual, regras departamentais e PT-BR | Planejado; cobertura a validar |
| Integrações com Gluo/vTiger, Tefway HUB e Tefway Remote | Roadmap |

## Modelo operacional

### Entrada e distribuição de chamados

Exemplos de endereços e filas **propostos**, sujeitos à confirmação e configuração:

| Canal de entrada | Destino inicial |
| --- | --- |
| `pedido@tefway.com.br` | Comercial / credenciamento |
| `suporte@tefway.com.br` | Suporte N1, com escalonamento para N2 |
| `administracao@tefway.com.br` | Administração |
| WhatsApp | Fila definida pelo número e pelas regras de roteamento |
| Portal do cliente / chat | Fila definida pela categoria da solicitação |

Respostas relacionadas devem continuar no chamado existente; novas solicitações devem abrir chamados conforme as regras de negócio. Transferências, reaberturas e encerramentos devem manter histórico e auditoria. Financeiro, homologação, desenvolvimento, RH e diretoria poderão ter filas próprias, mediante definição de escopo e acesso.

### Gestão do conhecimento

- **Knowledge Base externa:** orientações, manuais, FAQ de TEF, PIX, VPN e procedimentos destinados ao cliente.
- **Wiki interna:** runbooks, procedimentos, escalonamentos, políticas e conteúdo restrito às equipes autorizadas.
- Publicação externa somente após revisão de conteúdo e remoção de informações confidenciais.

## Arquitetura

```mermaid
flowchart TD
    EMAIL[Email] --> CORE
    PORTAL[Portal do cliente / Chat] --> CADDY[Caddy / HTTPS]
    WA[WhatsApp] --> ADAPTER[Adaptador QR Code - planejado]
    ADAPTER -.-> CORE
    META[WhatsApp Cloud API - nativo] --> CORE
    STAFF[Equipes Tefway] --> CADDY
    CADDY --> CORE[OpenDesk - Go API + workers + web]
    CADDY --> RT[Elixir / Phoenix]
    CORE --> PG[(PostgreSQL + pgvector)]
    CORE --> NATS[NATS JetStream embarcado]
    NATS --> RT
    CORE --> STORE[Armazenamento local / S3]
    CORE -.-> INT[Integrações Tefway - planejadas]
```

A arquitetura upstream utiliza PostgreSQL como fonte persistente, publicação de eventos transacional e um gateway dedicado para atualizações em tempo real. O NATS é incorporado ao processo Go no modo self-hosted. Redis e Kafka não são requisitos do núcleo; provedores externos podem ter dependências adicionais.

A integração QR Code deverá utilizar uma abstração de provedor, com ingestão idempotente, deduplicação, autenticação de webhooks, persistência de sessões, reentrega controlada e estados de entrega observáveis. O desenho final depende da POC. Conectores não oficiais estão sujeitos a mudanças do WhatsApp e risco de restrição da conta.

## Stack tecnológica

Referência: arquivos de configuração do upstream consultados em dezembro de 2026. Os manifests e lockfiles do checkout prevalecem sobre esta tabela.

| Camada | Tecnologia |
| --- | --- |
| API e workers | Go 1.27.x, Chi, Huma, River |
| Interface web | React 19, TypeScript, Vite, Tailwind CSS 4 |
| Estado e consultas | Zustand, TanStack Query e Router |
| Realtime | Elixir 1.18+, Phoenix 1.8, Channels |
| Eventos | NATS / JetStream |
| Dados | PostgreSQL 17, pgvector, pgx |
| Migrações | SQL, golang-migrate |
| Proxy e TLS | Caddy |
| Anexos | Filesystem ou armazenamento S3 compatível |
| Build | Go modules, Node.js 24 (imagem de build), pnpm, Mix |
| Testes | Go test, Vitest, ExUnit |
| Site e documentação | Astro / Starlight |
| Execução | Docker Engine + Docker Compose v2 |

## Estrutura do repositório

```text
Tefway-Atendimento/
├── admin/          # Painel administrativo da instância
├── brand/          # Identidade visual e tokens de design
├── cmd/            # Entrypoints Go
├── contracts/      # Contratos entre componentes
├── deploy/         # Dockerfiles e infraestrutura
├── desktop/        # Aplicação desktop
├── docs/           # Documentação upstream
├── internal/       # Domínio, API e processamento backend
├── ios/            # Aplicação iOS
├── migrations/     # Migrações SQL
├── qa/             # Ferramentas de validação
├── realtime/       # Gateway Elixir/Phoenix
├── scripts/        # Scripts auxiliares
├── site/           # Site institucional upstream
├── web/            # Web app, portal e widget
├── .env.example    # Modelo de desenvolvimento
├── docker-compose.dev.yml
├── docker-compose.yml
├── Makefile
├── LICENSE
└── README.md
```

## Execução local

### Opção A — Stack completa via Docker (recomendada para avaliação)

Requisitos: Linux, Git, Make, OpenSSL, Docker Engine com Compose v2 e suporte a BuildKit. A documentação upstream recomenda começar com 2 vCPUs e 4 GB de RAM para execução self-hosted; builds locais podem demandar mais recursos.

```bash
git clone git@github.com:tefway/Tefway-Atendimento.git
cd Tefway-Atendimento
```

Confira a disponibilidade do runtime:

```bash
docker version
docker compose version
make --version
openssl version
```

Em um checkout novo, sem `.env` de desenvolvimento, execute:

```bash
make selfhost-up
```

Esse alvo gera a configuração self-host com segredos locais e solicita o build das imagens a partir do checkout. Por padrão, a aplicação é acessada em **https://localhost**; o certificado da CA local do Caddy precisa ser validado e confiado no navegador. Não desabilite a verificação TLS globalmente.

Atenção: o Compose original publica as portas 80/443; verifique conflitos, regras de firewall e permissões para portas privilegiadas no Docker rootless. O lab não deve ser exposto à Internet. Em ambientes compartilhados, revise os binds antes de iniciar. Docker Compose é a referência upstream; compatibilidade com Podman deverá ser testada separadamente.

```bash
docker compose ps
docker compose logs -f --tail=100
```

Crie a primeira conta somente em ambiente isolado. Não conecte e-mails ou números de produção durante a POC.

Para interromper preservando volumes:

```bash
make selfhost-down
```

Não use `docker compose down -v` em ambientes com dados que precisam ser preservados.

### Opção B — Desenvolvimento com hot reload

Utilize um checkout/worktree separado da opção A para evitar mistura de configurações e conflito de portas. Instale as versões exigidas por `go.mod`, `web/package.json` e `realtime/mix.exs`, incluindo Erlang/OTP compatível, além de Docker Compose.

```bash
cp -n .env.example .env
chmod 600 .env
(cd web && pnpm install --frozen-lockfile)
(cd realtime && mix local.hex --force && mix local.rebar --force && mix deps.get)
make dev-db
```

Execute em três terminais separados, a partir da raiz:

```bash
# Terminal 1
make api
```

```bash
# Terminal 2
make realtime
```

```bash
# Terminal 3
make web
```

| Serviço | Endereço de desenvolvimento |
| --- | --- |
| Frontend | http://localhost:5173 |
| API | http://localhost:8080 |
| Realtime | ws://localhost:4000/socket |
| PostgreSQL | localhost:55432 |
| NATS | porta 4222 |

O driver de e-mail de desenvolvimento registra mensagens de verificação e convites nos logs da API. O Makefile e o Compose de desenvolvimento podem escutar em interfaces além de loopback; use ambiente isolado e restrinja acessos de rede.

Para parar, interrompa os processos nos terminais e execute:

```bash
docker compose -f docker-compose.dev.yml -p opendesk-dev down
```

## Qualidade e testes

```bash
# Backend
go build ./...
go vet ./...
go test ./...

# Frontend
(cd web && pnpm typecheck && pnpm lint && pnpm test)

# Gateway realtime
(cd realtime && mix test)

# Build do binário
make build
```

Algumas suítes exigem dependências e serviços ativos. Consulte `CONTRIBUTING.md`, `AGENTS.md`, `contracts/` e `qa/` antes de alterar interfaces entre módulos.

## Segurança e operação

- Nunca versionar `.env`, tokens, credenciais de e-mail, chaves privadas ou dados de clientes.
- Preservar a `CREDENTIALS_KEY` em backup seguro juntamente com o banco; sua perda impede a recuperação das credenciais cifradas.
- Validar isolamento entre clientes, equipes, notas internas e conteúdo da Wiki.
- Manter autenticação, autorização, auditoria, limites de acesso e integridade dos webhooks.
- Revisar telemetria, dependências, imagens, workflows e políticas de retenção antes de produção.
- Não utilizar contas ou dados de produção nas validações iniciais.
- Testar restauração de banco, anexos e segredos antes de promover uma versão.

## Roadmap

- [ ] Importar o histórico upstream e registrar a baseline.
- [ ] Validar build, runtime, dependências e segurança.
- [ ] Configurar identidade visual, PT-BR e filas departamentais.
- [ ] Validar e-mail-to-ticket, portal e bases de conhecimento.
- [ ] Comparar WAHA e Evolution API; definir contrato do adaptador WhatsApp.
- [ ] Validar reconexão, persistência de sessão, deduplicação e entrega de mensagens.
- [ ] Validar SLA, auditoria e relatórios operacionais.
- [ ] Definir integrações Tefway e critérios de piloto.
- [ ] Preparar publicação controlada e plano de rollback.

## Upstream, documentação e licença

Este projeto deriva do [OpenDesk](https://github.com/useopendesk/opendesk), disponibilizado sob a licença **Apache License 2.0**. O histórico, a licença e os avisos de terceiros devem ser preservados. Alterações Tefway serão identificadas no histórico Git e, quando exigido pela licença, nos arquivos modificados. O nome Tefway identifica esta iniciativa, não uma afiliação oficial com o upstream.

- [Documentação oficial](https://docs.opendesk.sh/)
- [Desenvolvimento](https://docs.opendesk.sh/contributing/)
- [Self-hosting](https://docs.opendesk.sh/self-hosting/)
- [Docker Compose](https://docs.opendesk.sh/self-hosting/docker-compose/)
- [Portal e Knowledge Base](https://docs.opendesk.sh/guides/knowledge-base/)
- [Wiki interna](https://docs.opendesk.sh/guides/wiki/)
- [WhatsApp Cloud API](https://docs.opendesk.sh/guides/whatsapp/)
- [Licença upstream preservada](LICENSE)

---

<div align="center">

**Tefway Atendimento** — Plataforma de atendimento e operações da Tefway.

</div>
