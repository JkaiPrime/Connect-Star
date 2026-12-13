# ConnectStar: inventário de propriedade intelectual e proveniência

> **RASCUNHO — SUJEITO À VERIFICAÇÃO DE TITULARIDADE E À REVISÃO JURÍDICA.**
> Este documento descreve fatos verificáveis nos repositórios. Não é parecer jurídico, não afirma titularidade e não altera nenhuma licença existente.

## 1. Como ler

Quatro classes, nesta ordem de certeza:

| Classe | Significado | Quem pode afirmar |
| --- | --- | --- |
| A. Upstream | Código de terceiros, sob a licença original, preservado | O texto da licença e o histórico Git |
| B. Dependências | Pacotes instalados (Go, npm, Elixir, imagens) com licenças próprias | Cada pacote |
| C. Modificações existentes | Alterações locais sobre código A, ainda sob a licença de A | Licença de A + histórico Git |
| D. Adições potencialmente independentes | Código novo, sem derivar de A, que pode ter titularidade própria | **Só após verificação (seção 5)** |

Autoria no Git é evidência de proveniência, **não** prova de titularidade (ver seção 5).

## 2. Repositório do produto (`Tefway-Atendimento`, módulo Go `github.com/useopendesk/opendesk`)

- **Licença do repositório:** Apache License 2.0 (`LICENSE` na raiz, preservado). **Não existe arquivo `NOTICE` na raiz**; nenhum foi criado nem removido. Se um upstream futuro trouxer `NOTICE`, ele deve ser preservado (Apache-2.0, seção 4(d)).
- **Upstream (classe A):** OpenDesk. O histórico tem 613 commits; os autores mais frequentes, por nome público no Git, são Matthew Meszaros, Aurélien, Daniel Olowoniyi, johncarterlives, Alex Hillman, Aftandil MMD e outros, além do bot dependabot. Todos permanecem como autores no Git. O histórico **não foi reescrito**.
- **Contribuições locais (classes C e D):** 49 commits de "Lucas Moreira", de 2026-12-11 a 2026-12-12 (a partir do commit `86e9d56d`), com 132 arquivos alterados (+10.818 / −1.928 linhas, excluindo catálogos de tradução) no momento deste inventário. Em geral são **modificações de arquivos upstream** (classe C): adaptador WhatsApp nativo, tradução PT-BR, identidade do produto, convites por líder de equipe, portal do cliente. Arquivos novos inteiramente escritos nesse período são candidatos à classe D, mas várias dessas partes **se integram a interfaces e tabelas do upstream**, o que não impede titularidade própria sobre o código novo, mas deve ser avaliado caso a caso pelo jurídico.
- **Fontes Geist:** SIL Open Font License 1.1 (`internal/helpdesk/helpsite/assets/OFL.txt`), preservada.
- **Componentes copiados no web:** listados em `web/THIRD_PARTY_NOTICES.md` (preservado).
- **Marca "opendesk":** o nome e o logotipo originais pertencem ao upstream; ConnectStar usa nome de produto configurável (`PRODUCT_NAME`) e não renomeia módulos Go, rotas de API, tabelas ou repositórios. A atribuição ao upstream permanece na licença, no histórico e nesta documentação.

## 3. Repositório do provedor WhatsApp (`Tefway-WhatsApp`)

- **Licença:** MIT, "Copyright (c) 2025 Nicolas Gudiño and contributors" (`LICENSE` preservado, inalterado). É um *fork* mantido do WuzAPI v1.1.1 (`TEFWAY.md` registra a base `db621dd0…`, o histórico raso e o inventário de patches).
- **whatsmeow** (`go.mau.fi/whatsmeow`, versão fixada em `go.mod`): **Mozilla Public License 2.0** (arquivo `LICENSE` do módulo). Copyleft por arquivo; o módulo **não foi modificado**. Qualquer alteração futura em arquivos do whatsmeow exigiria publicar essas alterações sob a MPL-2.0.
- **Contribuições locais:** 18 commits no histórico importado, 17 de "Lucas Moreira" e 1 de Nicolás Gudiño. Os *patches* locais (ingestão durável, mídia durável, guarda de exclusão) são modificações de arquivos MIT (classe C) e novos arquivos de teste/documentação. A licença MIT **permite** modificação e redistribuição sob termos próprios **desde que o aviso de copyright e a licença MIT sejam mantidos**.
- **Aviso de produto:** o WhatsApp é marca da Meta; o uso de cliente não oficial pode violar os termos do serviço. Isso é risco contratual/operacional, não de licença de software, e está fora do escopo deste inventário.

## 4. Dependências (classe B)

Não foi executado nenhum varredor de licenças de dependências nesta missão (sem rede e sem instalar ferramentas globais). **Pendência:** gerar o inventário de licenças de `go.mod`, `web/pnpm-lock.yaml`, `realtime/mix.lock` e das imagens de contêiner antes de qualquer distribuição. Os varredores de vulnerabilidade já usados (govulncheck, Trivy, `pnpm audit`) **não substituem** um inventário de licenças.

## 5. Titularidade: pendências (não resolvidas)

1. **Vínculo do desenvolvedor.** Há indícios de relação profissional entre o autor das contribuições locais e a Tefway (a natureza do vínculo não foi documentada para esta análise). A Lei nº 9.609/1998, art. 4º, atribui ao empregador/contratante, salvo estipulação em contrário, os direitos sobre programa desenvolvido durante vínculo expressamente destinado a pesquisa e desenvolvimento, ou em que a atividade do empregado/contratado esteja prevista ou decorra da natureza de suas funções. O §2º reserva ao empregado/contratado o programa gerado sem relação com o contrato e **sem uso de recursos, informações, instalações ou equipamentos** do empregador. **Não se presume** nenhuma das hipóteses: é preciso examinar contrato de trabalho/prestação de serviços, cláusulas de propriedade intelectual, quando e com quais recursos o código foi escrito.
2. **Contribuições de terceiros.** Não há acordo de cessão ou licença (CLA) com autores upstream; os direitos deles permanecem com eles, sob a licença original.
3. **Código gerado com assistência de IA.** Parte dos commits locais foi produzida com assistente de IA (a mensagem de commit não traz rodapé de atribuição, por convenção do projeto). O enquadramento de autoria e titularidade desse código é matéria para o jurídico.
4. **Acordos existentes entre Lucas Moreira e a Tefway** (contrato, política interna, aditivos) não foram fornecidos a esta análise.

**Enquanto 1 a 4 estiverem abertos, não se declara titularidade exclusiva sobre nenhuma contribuição, e nenhuma restrição proprietária deve ser ativada.**

## 6. Limites técnicos preservados

Nenhum servidor de licença, chave de ativação, telemetria, *kill switch* remoto ou restrição artificial foi (ou será) introduzido no produto. Os documentos `CONNECTSTAR-LICENSE-DRAFT.md` e `TEFWAY-CORPORATE-USE-LICENSE-DRAFT.md` são minutas contratuais, sem efeito técnico no software.

## Apêndice: inventário de licenças das dependências de execução (2026-12-12)

Fontes locais, sem rede: `go list -deps ./cmd/opendesk` com leitura do arquivo de licença de cada módulo no cache do Go (classificação por palavras-chave do texto, heurística) e `pnpm licenses list --prod` em `web/`. Não é parecer jurídico.

| Conjunto | Módulos/pacotes | Resultado |
| --- | --- | --- |
| Binário Go da API (126 módulos) | Apache-2.0 46, MIT 52, BSD 20, MPL-2.0 6, ISC 1, MIT 1 (`internal/thirdparty/douceur`, copiado) | Nenhuma licença copyleft forte. MPL-2.0 (copyleft por arquivo): `riverqueue/river` e subpacotes, `hashicorp/golang-lru/v2`. Dois módulos sem classificação automática foram lidos à mão: `coder/websocket` (ISC) e `aymerick/douceur` (MIT) |
| `web/` produção (306 pacotes) | MIT 252, ISC 33, Apache-2.0 8, BSD-3-Clause 7, OFL-1.1 2 (fontes Geist), Unlicense 2, 0BSD 1, combinações MIT/Apache/MPL 2 | `elkjs` 0.12.1: `EPL-2.0 OR GPL-3.0-or-later` (dupla; a opção EPL-2.0 é copyleft fraco; não é importado pelo código do app, entra por dependência transitiva). `khroma` 2.1.0: metadado sem licença, arquivo `license` é MIT |
| Provedor WhatsApp | MIT (WuzAPI), depende de `whatsmeow` MPL-2.0, não modificado | Ver seção do provedor acima |

Não cobertos: `admin/`, `desktop/`, `docs/`, `site/` (varridos só por nome em G00), Elixir (`realtime/mix.lock`, sem ferramenta no host), `ios/`, imagens-base de contêiner, módulos Go só de teste. A titularidade das adições locais continua **PENDENTE**; nenhuma restrição proprietária foi ativada.
