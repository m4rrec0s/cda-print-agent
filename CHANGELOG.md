# Changelog

## v1.4.0 — 2026-12-04

Atualização de segurança e confiabilidade. Requer o backend com o hardening de 04/12/2026 (cesto-damore-backend#6).

### Segurança
- **Atualizações verificadas:** o agente só aplica uma atualização anunciada pelo servidor e com `sha256` válido. O checksum é conferido antes de aplicar e de novo pelo `selfupdate`. Builds com chave pública embutida (`-ldflags "-X main.updatePublicKey=<base64 ed25519>"`) também exigem assinatura.
- **Release:** o workflow calcula o `sha256` do executável e registra a versão no backend com `X-Release-Key` (secret `AGENT_RELEASE_KEY`).
- **Nomes de arquivo:** `safeFileName` rejeita `.`/`..` e caracteres inseguros. Jobs com id inseguro são recusados.
- **Limite de mensagem:** a leitura do WebSocket aceita no máximo 4 MiB por mensagem.

### Confiabilidade
- **Reconexão:** backoff exponencial com jitter (até 60s), em vez de tentar a cada 5s.
- **Status de impressão:** status finais (impresso/falhou) são reenviados só até o servidor confirmar (`STATUS_CONFIRMED`), dentro de 24h. Isso evita sobrescrever reimpressões feitas pelo admin.
- **Filas longas:** heartbeat da fila local (`JOB_QUEUE_HEARTBEAT`) ao conectar e a cada 5 min, para o servidor não marcar como falha um job que só está esperando a vez.

### Compatibilidade
- A chave do agente (`PRINT_AGENT_KEY`) não muda; nenhuma configuração nova nos PCs.
- Agentes v1.3.0 recebem esta atualização normalmente. A partir da v1.4.0, toda atualização exige `sha256`.
