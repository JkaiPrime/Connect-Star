# ConnectStar: minuta de licença das adições próprias

> **RASCUNHO — SUJEITO À VERIFICAÇÃO DE TITULARIDADE E À REVISÃO JURÍDICA.**
> Sem efeito jurídico até que (i) a titularidade seja comprovada (`INTELLECTUAL-PROPERTY.md`, seção 5), (ii) o texto seja aprovado por advogado e (iii) haja assinatura formal. Não substitui nem altera `LICENSE` da raiz. Nenhuma restrição proprietária está ativa.

## Objetivo

Definir, **se e quando** a titularidade for comprovada, em que termos as **Adições ConnectStar** (classe D do inventário) podem ser usadas, sem afetar os direitos concedidos pelas licenças dos componentes de terceiros.

## 1. Estrutura em camadas (regra de precedência)

1. **Componentes de terceiros** (OpenDesk, Apache-2.0; WuzAPI, MIT; whatsmeow, MPL-2.0; dependências): continuam **exclusivamente** sob suas licenças. Nada nesta minuta restringe esses direitos.
2. **Modificações de arquivos de terceiros** (classe C): seguem a licença do arquivo original. Em Apache-2.0, arquivos modificados devem trazer aviso de modificação, preservar avisos de copyright, patente e atribuição, e a licença deve acompanhar a redistribuição (seção 4).
3. **Adições ConnectStar** (classe D): objeto desta minuta, **somente** se identificadas por lista de arquivos aprovada pelo jurídico (anexo a ser produzido).

Em caso de conflito, prevalece a camada de número menor.

## 2. Pontos a decidir (proposta, não decisão)

| Tema | Proposta inicial |
| --- | --- |
| Licenciante | Lucas Moreira, **sujeito à confirmação jurídica de titularidade** |
| Escopo | Adições ConnectStar listadas em anexo; exclui upstream e dependências |
| Natureza | Licença não exclusiva, intransferível salvo acordo, sem cessão de direitos patrimoniais |
| Uso interno do licenciado | Permitido, em quantidade ilimitada de usuários e tickets (ver minuta específica da Tefway) |
| Revenda, sublicenciamento, distribuição comercial das adições | Reservados ao licenciante, salvo autorização escrita |
| Código aberto de terceiros | Mantém todos os direitos concedidos pelas licenças originais |
| Marca "ConnectStar" | Nome do produto; uso de marca depende de registro/ajuste próprio, não concedido por esta minuta |
| Suporte e manutenção | Sem obrigação implícita; contratados à parte |
| Garantia | Conforme negociação; padrão "no estado em que se encontra" para código aberto de terceiros |
| Dados e LGPD | A licença de software não trata dados pessoais; ver minuta Tefway, cláusula de dados |
| Lei nº 9.609/1998 | Aplicável; ver art. 4º e a seção 5 do inventário. Não se presume titularidade do empregado/contratado |

## 3. O que esta minuta **não** faz

- Não relicencia código upstream nem de terceiros.
- Não declara que todas as contribuições pertencem a Lucas Moreira.
- Não cria licenciamento por chave, ativação, telemetria ou bloqueio remoto, e o software **não** os terá.
- Não afasta o direito de terceiros autores de reivindicar o que lhes pertence.

## 4. Pendências para o jurídico

1. Anexo A: lista de arquivos e diretórios da classe D, por commit.
2. Prova de titularidade (contratos, e-mails, política de PI, uso de recursos, datas).
3. Compatibilidade com a política interna de licenças do licenciado.
4. Cláusula de atualização de avisos de terceiros em cada distribuição (`LICENSE`, `THIRD_PARTY_NOTICES`).
5. Inventário de licenças de dependências (seção 4 do inventário).
6. Foro, lei aplicável e resolução de conflitos.
