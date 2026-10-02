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

### 2. Avaliar o modelo de embeddings

O acervo é pequeno, então reindexar custa pouco. O ganho precisa ser medido mesmo assim, porque a troca afeta hive_mind e hive_atlas ao mesmo tempo.

**Por que avaliar:** `nomic-embed-text` (v1, 768 dimensões) foi treinado sobretudo em inglês, e as notas da HIVE misturam português e inglês.

| Candidato no Ollama | Dimensões | Contexto | Observação |
| --- | --- | --- | --- |
| `nomic-embed-text` | 768 | 2.048 tokens no Ollama | Base atual |
| `nomic-embed-text-v2-moe` | 768 | 512 tokens | Multilíngue; o contexto curto exige chunks menores que os 2.000 caracteres atuais |
| `embeddinggemma` | 768 (reduzível) | 2.048 | Multilíngue, ~300M parâmetros |
| `qwen3-embedding:0.6b` | até 1.024 (reduzível) | 32.768 | Multilíngue, mais pesado |
| `bge-m3` | 1.024 | 8.192 | Multilíngue, mais pesado |

**Como medir:**

1. Ampliar o corpus sintético `server/testdata/eval/` com notas e consultas em português e consultas que misturam os dois idiomas (hoje são 11 consultas, pouco para separar modelos).
2. Criar um teste de avaliação ativado por variável de ambiente (por exemplo, `HIVE_EVAL_OLLAMA_MODEL`) que usa o Ollama local de verdade com o Qdrant em memória dos testes. Assim a avaliação não precisa de Qdrant real nem do acervo privado.
3. Medir Recall@5, MRR, tempo de indexação e memória do Ollama para cada candidato. Incluir `python3 -m atlas.eval` do hive_atlas.
4. **Regra de decisão:** trocar só se o candidato ganhar pelo menos 5 pontos de Recall@5 sem custo de memória que inviabilize o servidor. Se ganhar, trocar no hive_mind e no hive_atlas juntos, recriar as collections e registrar nome e digest do modelo em cada ponto.

Os modelos candidatos precisam ser baixados (`ollama pull`), centenas de MB cada.

### 3. Serviço Mind em Go

Decidido em `../api-hive-center/plano-versao-piloto.md`: busca, contexto, catálogo, status de escopo e ingestão vão para um serviço Go que reaproveita os pacotes deste repositório. Preparação aqui:

- Separar de `server/` o que o serviço vai importar (escopo, normalização de ativos, busca, contexto, catálogo, revisões) das partes que são só do cliente (watcher, CLI, launcher). Fazer como refatoração com os testes atuais verdes, sem mudar comportamento.
- Manter o MCP local com o mesmo contrato de tools, trocando só o backend quando a spec 005 existir.

### 4. Ajustes de documentação

- `README.md` e `docs/spec/00-system-invariants.md`: registrar que o protocolo MCP é negociado pelo SDK oficial.
- Corrigir no documento de arquitetura do ecossistema: hive_burp é Go (não Python), o Qdrant do Atlas é opcional, e o invariante de `program_id` vale para conteúdo de programa, não para o acervo geral aprovado.
