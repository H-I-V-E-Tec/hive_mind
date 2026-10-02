# Plano da versão piloto: hive_mind

Data: 2026-10-02. Reúne as alterações no hive_mind decididas na revisão de tecnologias do ecossistema e no desenho do `hive_burp`. Os planos dos outros projetos estão em `../hive_atlas/plano-versao-piloto.md`, `../api-hive-center/plano-versao-piloto.md` e `../hive_burp/plano-versao-piloto.md`.

## Feito nesta revisão

| Alteração | Arquivos | Verificação |
| --- | --- | --- |
| MCP migrado para o SDK oficial `github.com/modelcontextprotocol/go-sdk` v1.8.0. O servidor deixa de anunciar sempre `2024-11-05` (incompatível com `outputSchema`/`structuredContent`) e passa a negociar a versão. As tools, os schemas, a decodificação estrita e os códigos de erro (`-32602`, `-32603`) foram mantidos. | `server/mcp.go`, `server/ingestion_report.go` | `server/mcp_test.go`: negociação ≥ `2025-06-18`, tools anunciadas, argumento desconhecido → `-32602`, reader sem `ingest_workspace`, `get_sync_status` |
| Comando de leitura `scope status <program_id> [--json]`, para readers e writers. Devolve status, `scope_revision` e regras aprovadas normalizadas, reconstruídas do documento de escopo publicado. Não grava registros. | `server/scope.go`, `server/server.go`, `docs/spec/07-operational-cli.md`, `../guias/GUIA_CLI_E_MCP.md` | `server/scope_status_test.go`: reader recebe regras aprovadas, programa sem aprovação não grava, `program_id` inválido recusado |

`go test -race ./...` e `go vet ./...` passam. Um teste de ponta a ponta com o cliente de IA real (Codex/Claude) pelo launcher do `hive_instance` ainda precisa ser feito antes do release.

## Pendente

### 1. Repassar `scope` no launcher do hive_instance

O `../hive_instance/scripts/hive.py` só repassa `validate`, `status` e `ingest` ao binário. O hive_burp vai chamar `hive scope status <program_id> --json`. Acrescentar `scope` à lista de comandos delegados (linha do `delegate`), com teste. Mudança pequena, no outro repositório.

### 2. Modelo de embeddings: avaliado em 2026-10-02

**Resultado: todos os modelos multilíngues superam com folga o `nomic-embed-text` atual. Recomendação: `qwen3-embedding:0.6b`.** A troca não foi aplicada: ela exige recriar as collections de produção do hive_mind e do hive_atlas juntas, e isso é uma decisão de operação.

**Como foi medido.** Um teste temporário usou o Ollama local de verdade com o Qdrant em memória dos testes. O teste e o corpus foram removidos depois da decisão. O corpus tinha 16 notas fictícias do programa `demo` (metade em português, metade em inglês) e 24 consultas parafraseadas; metade das consultas está no idioma oposto ao do documento relevante. Ollama 0.34.3, CPU de 8 núcleos, 11 GB de RAM.

Modo `dense` (o padrão de produção), sem prefixos de tarefa, que é como o cliente envia hoje:

| Modelo | Recall@1 | Recall@5 | MRR | Tamanho | Indexação (17 docs) |
| --- | --- | --- | --- | --- | --- |
| `nomic-embed-text` (atual) | 0,333 | 0,542 | 0,418 | 274 MB | 8,5 s |
| `embeddinggemma` | 0,833 | 1,000 | 0,906 | 621 MB | 5,8 s |
| `nomic-embed-text-v2-moe` | 0,917 | 1,000 | 0,958 | 957 MB | 20,9 s |
| `qwen3-embedding:0.6b` | 0,958 | 1,000 | 0,979 | 639 MB | 18,1 s |
| `bge-m3` | 1,000 | 1,000 | 1,000 | 1,2 GB | 11,8 s |

**Leitura:**

- O modelo atual acerta o documento certo em primeiro lugar em só um terço das consultas. Os candidatos acertam entre 83% e 100%. O ganho passa muito dos 5 pontos de Recall@5 exigidos pela regra de decisão.
- Entre os três melhores, a diferença é de uma consulta em 24. O corpus é pequeno e satura em Recall@5, então o desempate é por custo. `qwen3-embedding:0.6b` tem quase a mesma qualidade do `bge-m3` com metade do tamanho e contexto de 32 mil tokens, sem risco de truncar os chunks de 2.000 caracteres. O `nomic-embed-text-v2-moe` só aceita 512 tokens, o que exigiria chunks menores.
- Quando os embeddings forem para o servidor (serviço Mind), o tamanho pesa menos e o `bge-m3` vira opção. Vale repetir a avaliação com um corpus maior antes dessa troca.
- **Prefixos de tarefa** (`search_query:` etc.) não trouxeram ganho: nomic v1 piorou (Recall@5 0,458), v2 e gemma ficaram iguais ou um pouco abaixo, qwen igual. O cliente pode continuar enviando o texto puro.
- **Modo `hybrid` piorou em todos os modelos bons** (Recall@5 entre 0,71 e 0,88). Com consultas parafraseadas, o lado lexical não encontra termos em comum e a fusão RRF dilui o resultado denso. Manter `dense` como padrão; usar `hybrid` só para buscas por identificadores exatos.

**Para aplicar a troca (operação, fora deste checkout):**

1. Instalar o modelo no Ollama de cada cliente (`ollama pull qwen3-embedding:0.6b`) e trocar `EMBEDDING_MODEL` na configuração do `hive_instance`.
2. Recriar as collections do hive_mind com a nova dimensão (1.024) e reingerir pelo writer.
3. No hive_atlas, recriar `atlas_signals_v01`, repovoar com `python3 -m atlas.push` e rodar `python3 -m atlas.eval`.
4. Verificar a busca com o modelo novo pelo harness de avaliação existente (`server/eval.go`).

### 3. Serviço Mind em Go

Decidido em `../api-hive-center/plano-versao-piloto.md`: busca, contexto, catálogo, status de escopo e ingestão vão para um serviço Go que reaproveita os pacotes deste repositório. Preparação aqui:

- Separar de `server/` o que o serviço vai importar (escopo, normalização de ativos, busca, contexto, catálogo, revisões) das partes que são só do cliente (watcher, CLI, launcher). Fazer como refatoração com os testes atuais verdes, sem mudar comportamento.
- Manter o MCP local com o mesmo contrato de tools, trocando só o backend quando a spec 005 existir.

### 4. Ajustes de documentação

- `README.md` e `docs/spec/00-system-invariants.md`: registrar que o protocolo MCP é negociado pelo SDK oficial.
- Corrigir no documento de arquitetura do ecossistema: hive_burp é Go (não Python), o Qdrant do Atlas é opcional, e o invariante de `program_id` vale para conteúdo de programa, não para o acervo geral aprovado.
