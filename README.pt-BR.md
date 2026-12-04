# sweep

**O Mole limpa quando você pede. O sweep vigia e age antes de o disco encher.**

O sweep é um binário Go estático e pequeno para desktops Linux. Foi feito no
Arch com Hyprland/Wayland e funciona em qualquer distro com systemd. Ele vigia
o espaço livre e te avisa com uma notificação que tem o botão **Clean now**.
Quando o espaço fica crítico, limpa sozinho. Também instala os timers e as
configurações de gerenciador de pacotes que evitam que o disco encha de novo.

Com o [Mole](https://github.com/tw93/Mole) instalado, o sweep roda `mo clean`
primeiro (e `mo purge` só se você ativar). Sem o Mole, usa as próprias regras.
[English version](README.md).

```
$ sweep
Level: ok

  /                181G free of 476G      61% used  ok       (warn < 40.0G, act < 15.0G)  btrfs

Thresholds:   warn_free=40G  act_free=15G  auto on act: safe
Last check:   12m ago
Last clean:   3d ago (freed 6.2G)
Mole:         installed (0.8.0) - safe/deep cleans delegate to mo
Reclaimable:  ~1.9G in known dev caches ('sweep scan' for the full list)
```

## Por que o sweep

| | Mole | sweep |
|---|---|---|
| Quando | quando você roda | sempre: checagem de hora em hora e limpeza semanal |
| Gatilho | você | limites (`warn_free`, `act_free`, em tamanho ou %) |
| Retorno | terminal | notificação com botão **Clean now** e módulo do waybar |
| Caches de dev | muitos caches de sistema e de apps | acrescenta pnpm store prune, yarn berry, uv, navegadores do Playwright e do Puppeteer, Electron e Gradle, com filtro de idade onde importa |
| Worktrees de agentes de IA | o `mo purge` remove artefatos de build de projetos que ele considera antigos (veja o README do Mole) | `node_modules` de worktrees vinculadas **paradas** dentro dos seus projetos (`<repo>/.claude/worktrees/*`, `orca/workspaces/*/*`, …); o checkout principal nunca é tocado |
| Docker | veja o README do Mole | `docker builder prune --filter until=168h` (nível deep) |
| Prevenção | — | timers do systemd do usuário, clean-after do yay/paru, hook do paccache e limite do journald (comandos impressos; só aplicados com `--system`) |

O sweep complementa o Mole, não o substitui. Com o Mole instalado, a limpeza
do sweep roda `mo clean` primeiro e pula as próprias regras para o que o Mole
já cobre. O Mole decide sozinho o que apaga, então as proteções do sweep não
valem para ele (veja [Comandos delegados](#comandos-delegados)).

## Instalação

```sh
curl -fsSL https://raw.githubusercontent.com/albuquerquesz/sweep/main/install.sh | sh
```

O script baixa a versão mais recente (amd64 ou arm64), confere o SHA-256 com o
`checksums.txt` e instala em `~/.local/bin/sweep`, sem sudo. Para compilar do
código-fonte (Go 1.24+):

```sh
git clone https://github.com/albuquerquesz/sweep && cd sweep
make install            # build estático (CGO_ENABLED=0) em ~/.local/bin
```

Depois:

```sh
sweep doctor                     # o que funciona, o que falta e como corrigir
sweep guard install --dry-run    # revise
sweep guard install              # checagem de hora em hora + limpeza semanal
```

O Mole é opcional. O comando de instalação, tirado do README do Mole, é
`curl -fsSL https://raw.githubusercontent.com/tw93/Mole/linux/install.sh | bash`.
O `sweep doctor` mostra esse comando e nunca o executa.

### Autocompletar no shell

```sh
sweep completion bash > ~/.local/share/bash-completion/completions/sweep
sweep completion fish > ~/.config/fish/completions/sweep.fish
sweep completion zsh  > "${fpath[1]}/_sweep"   # ou, no ~/.zshrc: source <(sweep completion zsh)
```

### Desinstalação

```sh
sweep guard uninstall                 # para e remove os timers do usuário
rm ~/.local/bin/sweep
rm -r ~/.config/sweep ~/.local/state/sweep   # configuração, histórico e estado (opcional)
```

O `guard uninstall` não mexe nas configurações do yay/paru nem nas de sistema.

## Comandos

| comando | o que faz |
|---|---|
| `sweep` / `sweep status [--json\|--waybar]` | espaço livre por ponto de montagem, nível, limites, última checagem e limpeza, Mole, estimativa recuperável |
| `sweep check [--dry-run] [--no-wait]` | aplica a política abaixo; nunca é interativo |
| `sweep clean [--level safe\|deep \| --safe \| --deep] [--dry-run] [--yes\|-y] [--notify]` | mostra o plano com tamanhos, pede confirmação no terminal, limpa e informa o espaço realmente liberado; sai com código 1 se alguma ação falhar |
| `sweep scan [--json]` | lista tudo o que dá para recuperar, do maior para o menor, sem apagar nada |
| `sweep guard install\|uninstall\|status [--dry-run] [--system] [--replace-disk-guard] [--json]` | prevenção (veja abaixo) |
| `sweep waybar` | uma linha JSON para o waybar ([docs/waybar.md](docs/waybar.md)) |
| `sweep config [path\|edit\|init [--force]]` | mostra a configuração efetiva, o caminho dela, abre no `$EDITOR` ou grava os padrões comentados |
| `sweep history [--json] [--limit N]` | execuções anteriores, de `$XDG_STATE_HOME/sweep/history.jsonl` |
| `sweep doctor` | diagnóstico com as correções |
| `sweep completion bash\|zsh\|fish` | autocompletar no shell |
| `sweep version` | versão |

Todo comando aceita `--help`.

### Política do `check`

| nível | condição | ação |
|---|---|---|
| ok | livre ≥ `warn_free` | nada; o cooldown é zerado |
| warn | livre < `warn_free` | notificação com **Clean now**, que inicia `sweep clean --level safe --yes --notify` como unidade transitória do usuário |
| critical | livre < `act_free` | roda `auto_level_on_act` (`safe` por padrão; `deep` só se você pedir) e depois avisa quanto liberou |

Cada aviso só se repete se o nível piorar ou se passar o `cooldown` (6h por
padrão). Uma notificação que não chegou a ser mostrada (por exemplo, sem
daemon de notificação logo após o boot) não conta para o cooldown.

### Níveis de limpeza

**safe**
- `mo clean`, se o Mole estiver instalado e `protect` estiver vazio. Roda sem
  terminal e com tempo limite, então o Mole pula as etapas que pedem sudo.
- Caches do bun, npm e yarn v1, pelo comando de cada ferramenta (com remoção
  direta do conteúdo como alternativa). Quando o `mo clean` roda, o sweep pula
  esses porque o Mole já cobre.
- O store do pnpm via `pnpm store prune` (arquivos de índice vazios, que fazem
  o prune falhar, são removidos antes).
- O cache global do yarn berry e `uv cache prune`.
- Caches do Playwright (sempre mantendo a revisão mais nova de cada
  navegador), Puppeteer, Electron, electron-builder e Gradle mais velhos que
  `cache_max_age_days`.
- Entradas de `~/.var/app/*/cache` mais velhas que `cache_max_age_days`,
  pulando apps em execução.
- `~/.cache/yay` e `~/.cache/paru/clone`, pulados enquanto yay, paru, makepkg
  ou pacman estiverem rodando.
- Itens da lixeira apagados há mais de `trash_max_age_days` dias, junto com o
  `.trashinfo` (que só é removido depois que o arquivo sai).

**deep**: tudo do safe, mais:
- `mo purge --yes`, só se o Mole estiver instalado, `protect` estiver vazio e
  você definir `mole_purge = true`. O purge do Mole remove artefatos de build
  (`node_modules`, `target`, `dist`, …) de todo projeto que ele considera
  antigo, **inclusive checkouts principais**, pelas regras dele.
- Pastas `.turbo` dentro dos seus projetos maiores que `turbo_max`.
- `node_modules` dentro de worktrees de agentes **paradas** (veja o modelo de
  segurança).
- `docker builder prune -f --filter until=168h`.

Depois de limpar, o sweep sincroniza e acompanha o espaço livre até ele parar
de mudar, porque o btrfs só devolve o espaço depois de confirmar a transação.

### Prevenção: `sweep guard`

**Nível do usuário** (sem sudo):
- `sweep-check.timer`: de hora em hora, com `OnBootSec=5min` e
  `Persistent=true`.
- `sweep-clean.timer`: semanal, com `Persistent=true` e prioridade baixa de
  CPU e disco.
- yay: `yay -Y --cleanafter --save`. paru: `CleanAfter` em
  `~/.config/paru/paru.conf` (ou `$PARU_CONF`). O paru lê um único arquivo de
  configuração, então, se o arquivo do usuário ainda não existe, o sweep copia
  o `/etc/paru.conf` antes; um arquivo que é symlink fica para você editar.

**Nível do sistema** (root):
- Um hook do pacman que roda `paccache -rk2` e `paccache -ruk0`.
- `paccache.timer`.
- Um drop-in do journald com `SystemMaxUse=500M`.

O que falta é impresso como comandos exatos. Só é aplicado com
`sweep guard install --system`, num terminal interativo, onde o sudo pode
pedir a senha. O sweep nunca roda sudo a partir de um timer.

## Configuração

O arquivo fica em `$XDG_CONFIG_HOME/sweep/config.toml`. Rode
`sweep config init` para criá-lo com os valores padrão comentados. As opções
estão no [README em inglês](README.md#configuration). `protect` vale para as
remoções feitas pelo próprio sweep; o Mole não conhece essa lista, então,
enquanto `protect` não estiver vazio, o sweep não roda o Mole.

## Modelo de segurança

Todo caminho que o **próprio** sweep apaga passa por uma única função
(`internal/safety`). Os comandos que o sweep delega estão em
[Comandos delegados](#comandos-delegados). Antes de remover, a função confere:

- O caminho é absoluto e limpo. A pasta pai é resolvida através de symlinks,
  então um diretório com symlink não leva a remoção para fora da raiz.
- O caminho resolvido fica **estritamente dentro** de uma das raízes
  permitidas para aquela regra. Nunca é a própria raiz: só o conteúdo dela
  sai.
- Toda raiz permitida fica estritamente dentro de `$HOME`, e nenhuma parte
  dela abaixo de `$HOME` é symlink. Exceções: as pastas base do XDG, os seus
  projetos e um link que aponta para dentro da própria pasta da ferramenta
  (o `~/.var/app/<id>/cache -> .cache` do Steam). Um
  `~/.cache/yay -> ~/Documents` plantado é recusado.
- O caminho não é recusado:
  - `/` e `$HOME` são recusados;
  - as pastas base do XDG e `~/.local`, as raízes de projeto e qualquer pasta
    acima delas também;
  - tudo o que for **igual, estiver dentro ou acima** de algo em `protect` ou
    de um segredo embutido (`~/.ssh`, `~/.gnupg`, keyrings,
    `~/.password-store`).
- Regras que miram um nome (`.turbo`, `node_modules`) precisam bater
  exatamente.
- O caminho é seu e está no mesmo sistema de arquivos da raiz. Pontos de
  montagem são recusados.

A remoção nunca segue symlinks: o link é removido e o alvo fica intacto. A
varredura trabalha com diretórios abertos (`openat` com `O_NOFOLLOW`,
`unlinkat`), então uma pasta trocada por um symlink no meio da remoção é
recusada em vez de seguida. Pastas somente leitura ficam graváveis antes de
serem esvaziadas. Uma árvore com qualquer coisa montada dentro, inclusive bind
mounts do mesmo dispositivo (lidos de `/proc/self/mountinfo`), é recusada
antes de qualquer remoção, e o ID de montagem de cada pasta é conferido de
novo durante a varredura.

O `node_modules` de uma worktree de agente só é removido quando:

- a worktree é **vinculada**: o `.git` é um arquivo que aponta para
  `<repo>/.git/worktrees/`. O checkout principal nunca é tocado;
- ela não está travada (locked);
- o último commit, o index, o HEAD, o `logs/HEAD` e todos os arquivos e pastas
  da árvore (menos `node_modules` e `.git`) têm mais de `stale_days` dias,
  então uma edição não commitada lá no fundo de `src/` conta como atividade;
- nenhum processo está com o diretório de trabalho dentro dela. Isso e os
  horários de edição são conferidos de novo logo antes de apagar.

Só as pastas `node_modules` da worktree saem. O sweep nunca apaga código-fonte.
O `--dry-run` não faz nenhuma alteração, e os testes provam isso com um
sistema de arquivos e um executor de comandos falsos que falham em qualquer
escrita.

### Comandos delegados

Estes rodam a limpeza da própria ferramenta. Quem decide o que sai é a
ferramenta, não o `internal/safety`, então `protect`, as regras de worktree
parada e a garantia sobre o checkout principal não valem para eles:

| comando | nível | o que pode remover |
|---|---|---|
| `mo clean` | safe | caches de sistema e de apps, pelas regras do Mole. Não roda com `protect` definido. |
| `mo purge --yes` | deep, só com `mole_purge = true` | artefatos de build de projetos que o Mole considera antigos, **inclusive checkouts principais**. Não roda com `protect` definido. |
| `bun pm cache rm -g`, `npm cache clean --force`, `yarn cache clean` | safe | o cache global da ferramenta |
| `pnpm store prune` | safe | pacotes do store que nenhum projeto usa |
| `uv cache prune` | safe | entradas não usadas do cache do uv |
| `docker builder prune -f --filter until=168h` | deep | build cache do Docker sem uso há 7 dias, em `/var/lib/docker` |

## Arquivos

| caminho | conteúdo |
|---|---|
| `$XDG_CONFIG_HOME/sweep/config.toml` | configuração |
| `$XDG_STATE_HOME/sweep/history.jsonl` | um objeto JSON por execução; rotacionado em 5 MB |
| `$XDG_STATE_HOME/sweep/state.json` | última checagem, último nível, cooldowns, estimativa em cache |
| `~/.config/systemd/user/sweep-*.{service,timer}` | gravados pelo `sweep guard install` |

## Créditos

Ao [Mole](https://github.com/tw93/Mole), de tw93 e colaboradores. Ele faz a
limpeza pesada e inspirou várias das proteções do sweep.

## Licença

GPL-3.0 ou posterior (`SPDX-License-Identifier: GPL-3.0-or-later`). Veja o
arquivo [LICENSE](LICENSE).
