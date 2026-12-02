# Trip Scheduler API

API para receber viagens rodoviárias de um sistema legado, alocar motorista e veículo sem sobreposição de horários, cancelar viagens e consultar ou exportar a escala diária por garagem.

A aplicação usa Go 1.25, `net/http`, PostgreSQL 16 (compatível com 15), `pgx/v5` com `pgxpool` e Goose com migrations embutidas. A versão de `pgx/v5` usada pelo módulo requer Go 1.25. Os testes usam `testing`, `httptest` e um PostgreSQL separado.

## Pré-requisitos

- Para execução em containers, Docker Engine em execução e Docker Compose.
- Para execução local, Go 1.25 ou superior, PostgreSQL 15 ou 16 e um banco vazio para a aplicação. A conta usada nas migrations precisa criar objetos no schema e deve ter permissão para instalar `btree_gist` caso a extensão ainda esteja ausente.
- Para testes de integração, um banco separado e uma conta com permissão para criar schemas. Para `-race`, CGO habilitado e um compilador C compatível.

## Endpoints

| Método | Rota | Operação |
| --- | --- | --- |
| GET | `/health` | Verifica a conexão com o PostgreSQL |
| POST | `/sync/trips` | Sincroniza um lote do legado e retorna o resultado de cada item |
| POST | `/trips/{id}/allocate` | Aloca ou substitui o par motorista e veículo |
| POST | `/trips/{id}/cancel` | Cancela a viagem e libera os recursos |
| GET | `/garages/{code}/daily-schedule?date=AAAA-MM-DD` | Consulta a escala em JSON |
| GET | `/garages/{code}/export?date=AAAA-MM-DD` | Baixa a escala em largura fixa |

Os exemplos HTTP usam `curl` em shell POSIX. No Windows PowerShell, use `curl.exe` para chamar o executável. Nos exemplos multilinha, use uma única linha ou a continuação de linha do PowerShell. Também é possível enviar os corpos JSON a partir de um arquivo com `--data-binary '@corpo.json'`.

## Iniciar com Docker

Inicie os serviços com Docker e o subcomando `compose`.

```sh
docker compose up --build
```

Consulte a saúde da API em outro terminal.

```sh
curl -i http://localhost:8080/health
```

O Compose espera o PostgreSQL 16 ficar saudável antes de iniciar a API. Os dados de desenvolvimento ficam em um volume persistente. O serviço usa uma URL própria para alcançar o banco pelo nome `postgres` na rede do Compose. A API e as portas dos bancos são publicadas apenas em loopback no host.

Para trocar a porta ou o descanso configurado, defina `PORT` ou `REST_MIN_HOURS` no shell ou em um arquivo `.env` antes de executar o Compose.

## Ambiente local

Para executar a API diretamente no host, inicie o PostgreSQL local. Em uma instalação sem Docker, crie o banco vazio com uma conta PostgreSQL de desenvolvimento com as permissões descritas nos pré-requisitos. O exemplo pressupõe o cliente `createdb` disponível e a conta local `postgres`.

```sh
createdb -h localhost -U postgres trip_scheduler
```

Se preferir usar Docker apenas para o banco, use o serviço `postgres` do Compose.

```sh
docker compose up -d --wait postgres
```

O programa lê as variáveis do processo. Ajuste a URL à conta e à senha do PostgreSQL local. Em um shell POSIX, copie `.env.example` para `.env` e exporte os valores antes de iniciar.

```sh
cp .env.example .env
set -a
. ./.env
set +a
go run ./cmd/api
```

Em PowerShell, defina as variáveis diretamente na sessão. Para rodar a API com a configuração padrão:

```powershell
$env:DATABASE_URL = 'postgresql://postgres:postgres@localhost:5432/trip_scheduler'
go run ./cmd/api
```

| Variável | Uso |
| --- | --- |
| `DATABASE_URL` | URL PostgreSQL obrigatória, com host. |
| `PORT` | Porta HTTP de 1 a 65535. Padrão 8080. |
| `REST_MIN_HOURS` | Duração não negativa em horas, com suporte a frações. Padrão 8. A API lê e valida o valor na inicialização. |
| `TEST_DATABASE_URL` | URL exclusiva para a integração com um banco separado. |

```sh
curl -i http://localhost:8080/health
```

`GET /health` verifica uma conexão com o PostgreSQL por meio do pool, com prazo de dois segundos. A rota retorna HTTP 200 com `{"status":"ok"}` ou HTTP 503 com o código `DATABASE_UNAVAILABLE`.

## Organização

- `cmd/api` lê e valida o ambiente, abre e verifica o pool, aplica as migrations e carrega os dados de referência antes de iniciar o servidor HTTP. O encerramento por SIGINT ou SIGTERM dá até dez segundos para as requisições em andamento antes de fechar o pool.
- `internal/store` configura as conexões com `pgxpool` e carrega garagens e terminais na inicialização.
- `internal/httpapi` registra as rotas com `net/http` e centraliza as respostas JSON de erro. O serviço usa logs estruturados com `log/slog`.
- `internal/trip` define os tipos de domínio e as funções puras de conversão de horários, validação de datas e cálculo do descanso.
- `internal/export` gera a escala de largura fixa a partir dos dados e do instante de geração recebidos, o que permite validar o arquivo byte a byte em testes.
- `migrations` executa o Goose com o sistema de arquivos embutido no binário e um advisory lock de sessão para serializar execuções simultâneas. Os arquivos SQL versionados ficam em `migrations/sql/`.

O binário inclui a base de fusos IANA por meio de `time/tzdata`. A imagem multi-stage contém o executável e os certificados de CA e roda com um usuário sem privilégios.

O serviço usa Go e `net/http` para concentrar configuração, HTTP e ciclo de vida em um executável. A divisão em quatro pacotes internos separa HTTP, persistência, domínio e exportação. O SQL parametrizado com `pgx` deixa explícitos o controle de versão, os intervalos e a ordem dos locks. O seed SQL é reproduzível pelas migrations e as factories tornam os cenários de teste independentes. Os testes com PostgreSQL real exercitam exclusões, bloqueios e rollback.

## Schema e alocação

A migration transacional `001_schema.sql` cria `garages`, `terminals`, `drivers`, `vehicles` e `trips`. A alocação é um par opcional de chaves estrangeiras em `trips`. Uma viagem cancelada fica sem alocação, e os recursos podem pertencer a outras garagens.

O PostgreSQL usa instantes `TIMESTAMPTZ` e exclusões GiST com `btree_gist`. O motorista ocupa `[departure_at, rest_until)` e o veículo ocupa `[departure_at, arrival_at)`. Uma partida no instante em que o intervalo anterior termina é permitida. O índice `trips_garage_departure` dá suporte às consultas por garagem e horário de partida.

O banco valida que `rest_until` é igual ou posterior à chegada. A sincronização soma à chegada em UTC a duração configurada por `REST_MIN_HOURS`.

O rollback remove as cinco tabelas em ordem inversa das dependências e preserva `btree_gist`, que pode ser usada por outros objetos.

## Fusos horários e dados de referência

A aplicação normaliza os horários para UTC e o PostgreSQL armazena os instantes em `TIMESTAMPTZ`. Assim, a ordenação e a comparação de intervalos usam a mesma linha do tempo para todos os terminais. A partida é interpretada no fuso IANA da origem, onde a viagem começa, e a chegada no fuso IANA do destino, onde termina. A formatação local aplica novamente o fuso correspondente. Uma data de escala é validada como data de calendário no formato `AAAA-MM-DD`. O dia de uma viagem é determinado pela data local da partida.

No exemplo Cuiabá–Goiânia, `2026-12-01T20:00:00` em Cuiabá corresponde a `2026-12-02T00:00:00Z`. A chegada em Goiânia às 11h do dia 2 corresponde a `2026-12-02T14:00:00Z`. A viagem dura 14 horas, encerra o descanso de oito horas às `2026-12-02T22:00:00Z` e pertence à data local de 1º de dezembro.

O parser exige o horário local no formato `AAAA-MM-DDThh:mm:ss`. Após interpretá-lo no fuso, formata o valor de volta e rejeita horários canônicos que o Go precisou ajustar em um salto de horário de verão. Por exemplo, `2018-11-04T00:30:00` em `America/Sao_Paulo` é rejeitado. Quando o relógio volta e uma hora ocorre duas vezes, a estratégia pode aceitar a ocorrência escolhida pelo Go. A detecção completa dessa ambiguidade fica fora do escopo.

Após aplicar as migrations, o store lê garagens e terminais, resolve os fusos com `time.LoadLocation` e entrega os mapas ao roteador por injeção manual. Uma consulta com erro ou um fuso inválido impede que a API abra a porta HTTP. Os mapas são privados e as consultas por código retornam valores, o que permite leituras concorrentes durante o atendimento. Alterações nas tabelas de referência exigem reiniciar a aplicação porque a leitura ocorre na inicialização.

## Dados de demonstração

Na inicialização, o Goose aplica `001_schema.sql` e depois `002_seed.sql`. Em um banco vazio, o seed insere 3 garagens, 6 terminais, 30 motoristas, 20 veículos e 60 viagens. São 20 viagens alocadas, 30 pendentes e 10 canceladas.

| Código | Garagem |
| --- | --- |
| `GAR01` | Garagem Centro-Oeste |
| `GAR02` | Garagem Norte |
| `GAR03` | Garagem Nordeste |

| Código | Terminal | Fuso IANA |
| --- | --- | --- |
| `BSB` | Brasília | `America/Sao_Paulo` |
| `GYN` | Goiânia | `America/Sao_Paulo` |
| `FOR` | Fortaleza | `America/Fortaleza` |
| `CBA` | Cuiabá | `America/Cuiaba` |
| `PVH` | Porto Velho | `America/Porto_Velho` |
| `MAO` | Manaus | `America/Manaus` |

As partidas cobrem **1 a 7 de dezembro de 2026**, pela data local da origem. A viagem pendente `V20261201001` sai de Cuiabá em 1º de dezembro às 20h e chega a Goiânia no dia 2 às 11h. Seus instantes UTC são `2026-12-02T00:00:00Z` para a partida, `2026-12-02T14:00:00Z` para a chegada e `2026-12-02T22:00:00Z` para o fim do descanso. O motorista `12345` e o veículo `40512` estão disponíveis para essa viagem. As demais viagens têm identificadores de `DEMO00001` a `DEMO00059`. As matrículas `20001` a `20029` e os prefixos `41001` a `41019` completam os recursos de demonstração.

O seed usa **oito horas fixas de descanso**. Alterar `REST_MIN_HOURS` mantém intactos os instantes já gravados. Use `REST_MIN_HOURS=8` para manter a mesma regra nos dados de demonstração e nas gravações futuras feitas pelo aplicativo.

O Goose registra a versão aplicada, e novas inicializações mantêm as contagens. Uma colisão de chave natural aborta a migration inteira. O rollback da versão 002 usa as chaves naturais da demonstração e falha se dados operacionais ainda referenciarem esses registros. Reserve essas chaves para a demonstração enquanto a versão 002 estiver aplicada.

## Sincronização de viagens

`POST /sync/trips` recebe um objeto JSON com o array `trips`. O limite é **5 MiB** por requisição e **1000 itens** por lote. O corpo acima do limite recebe HTTP 413. JSON global malformado, envelope inválido, conteúdo após o objeto JSON ou excesso de itens recebem HTTP 400.

O exemplo cadastra uma viagem usando a garagem e os terminais do seed, em uma data fora do período dos dados de demonstração.

```sh
curl -s http://localhost:8080/sync/trips \
  -H 'Content-Type: application/json' \
  --data '{
    "trips": [{
      "external_id": "V20261210001",
      "garage_code": "GAR01",
      "line_code": "L1020",
      "origin": "CBA",
      "destination": "GYN",
      "departure": "2026-12-10T20:00:00",
      "arrival": "2026-12-11T11:00:00",
      "status": "scheduled",
      "updated_at": "2026-12-08T14:05:00Z"
    }]
  }'
```

```json
{
  "received": 1,
  "applied": 1,
  "ignored": 0,
  "failed": 0,
  "results": [
    {"index": 0, "external_id": "V20261210001", "result": "applied", "trip_id": 61}
  ]
}
```

Use o `trip_id` retornado nas rotas que recebem ID interno. Reenviar o mesmo evento retorna `ignored_stale`.

- A partida e a chegada são horas locais sem offset, interpretadas nos fusos da origem e do destino, respectivamente. A ordem é validada após a conversão para UTC.
- `external_id` identifica a viagem. O PostgreSQL só aplica eventos com `updated_at` estritamente maior que a versão gravada. O timestamp segue RFC3339, aceita offset explícito, é convertido para UTC e truncado ao microssegundo do PostgreSQL. Duas versões no mesmo microssegundo são tratadas como iguais.
- Os itens são tratados na ordem recebida, cada um em autocommit. Uma resposta HTTP 200 inclui os contadores e um resultado por item. `applied` inclui `trip_id`, `ignored_stale` abrange eventos antigos e repetidos e `failed` inclui a mensagem do item. O `index` começa em zero. A indisponibilidade do banco detectada durante a persistência retorna HTTP 503. Uma falha de schema ou permissão retorna HTTP 500. Itens já gravados permanecem aplicados e o lote pode ser reenviado.
- Eventos mais recentes do legado são a fonte de verdade. Uma atualização válida preserva a alocação. Em conflito de motorista ou veículo, uma nova operação mantém a guarda de versão, bloqueia a viagem e atualiza os horários com os dois recursos nulos. A resposta de reagendamento inclui `allocation_removed: true` se a operação encontrou e liberou uma alocação. Um deadlock permite uma única nova tentativa por item.
- Um cancelamento mais recente libera ambos os recursos na mesma operação e mantém o ID. Um evento `scheduled` posterior pode reativar a viagem como pendente.

## Alocação de motorista e veículo

`POST /trips/{id}/allocate` recebe o ID interno da viagem e um objeto JSON de até 16 KiB. Em um banco inicializado apenas com as migrations, a viagem de referência `V20261201001` tem ID 1 e pode ser alocada com os recursos do exemplo.

```sh
curl -s http://localhost:8080/trips/1/allocate \
  -H 'Content-Type: application/json' \
  --data '{"driver_registration":"00012345","vehicle_prefix":"40512"}'
```

O sucesso retorna HTTP 200.

```json
{"trip_id":1,"driver_registration":"00012345","vehicle_prefix":"40512","status":"allocated"}
```

A matrícula é uma string de um a oito dígitos que representa um inteiro positivo. Zeros à esquerda identificam o mesmo motorista e são preservados na resposta. O prefixo aceita de um a seis caracteres ASCII entre `A–Z` e `0–9`. Viagem, motorista e veículo podem pertencer a garagens diferentes. `allocated` descreve a situação da alocação na resposta. O status da viagem no banco permanece `scheduled`.

| HTTP | Campo `error` | Condição |
| --- | --- | --- |
| 400 | `invalid_request` | ID ou corpo inválido |
| 404 | `trip_not_found` | Viagem inexistente |
| 409 | `trip_cancelled` | Viagem cancelada |
| 409 | `driver_unavailable` | Sobreposição de viagens ou descanso insuficiente |
| 409 | `vehicle_unavailable` | Sobreposição de viagens do veículo |
| 413 | `body_too_large` | Corpo acima de 16 KiB |
| 422 | `driver_not_found`, `vehicle_not_found` | Recurso inexistente |
| 500 | `internal_error` | Erro inesperado de persistência |
| 503 | `database_unavailable` | Banco indisponível |

A transação bloqueia a viagem com `FOR UPDATE`, busca os recursos, adquire os advisory locks transacionais na ordem motorista e veículo e grava o par. Cada chave usa `bigint`. O motorista usa o ID positivo e o veículo usa o negativo, o que separa os dois conjuntos de chaves mesmo quando os IDs coincidem. As exclusion constraints do PostgreSQL validam os intervalos ocupados e garantem a disponibilidade mesmo entre caminhos de escrita diferentes. A fronteira exata do intervalo é permitida.

Uma realocação bem-sucedida libera o par anterior. Se falhar, o rollback mantém os dois recursos antigos. Repetir o mesmo par é permitido. O rollback tem prazo próprio de dois segundos, inclusive se o cliente cancelar a requisição. Os locks complementam as constraints e reduzem a disputa. Um deadlock ainda pode ocorrer e permite uma única nova tentativa da transação completa enquanto o contexto da requisição estiver ativo.

Os testes enviam dez requisições HTTP concorrentes para o mesmo par, para o mesmo motorista e para o mesmo veículo. Em cada disputa, verificam um sucesso, nove conflitos e uma única viagem alocada no banco. A suíte também cobre realocações concorrentes e alterações enviadas pelo legado.

## Cancelamento de viagens

`POST /trips/{id}/cancel` recebe o ID interno e dispensa corpo. O cancelamento libera os dois recursos na mesma operação e mantém a viagem no histórico. Repetir a chamada retorna HTTP 200 com o mesmo estado.

```sh
curl -s -X POST http://localhost:8080/trips/1/cancel
```

```json
{"trip_id":1,"status":"cancelled"}
```

IDs inválidos retornam `400 invalid_request`, viagens inexistentes retornam `404 trip_not_found`, indisponibilidade do banco retorna `503 database_unavailable` e erros inesperados retornam `500 internal_error`.

O `UPDATE` do cancelamento concorre pelo mesmo bloqueio de linha usado pela alocação e pela sincronização. Se a alocação concluir antes, o cancelamento libera os recursos. Se o cancelamento concluir antes, a alocação retorna `409 trip_cancelled`.

O cancelamento local preserva `source_updated_at`. Eventos antigos ou da mesma versão são ignorados. Um evento `scheduled` mais recente aplicado depois do cancelamento reativa a viagem como pendente, com os recursos livres. Um evento `cancelled` mais recente mantém a viagem cancelada e avança a versão do legado.

## Escala diária

`GET /garages/{code}/daily-schedule?date=AAAA-MM-DD` recebe o código da garagem e uma data de calendário obrigatória. A escala inclui viagens programadas e canceladas. Uma viagem que atravessa a meia-noite pertence ao dia em que partiu no fuso do terminal de origem, ainda que a partida em UTC ou a chegada local caiam no dia seguinte.

```sh
curl -s 'http://localhost:8080/garages/GAR01/daily-schedule?date=2026-12-01'
```

A viagem pendente de referência aparece nessa escala. Exemplo com apenas esse item na lista.

```json
{
  "garage_code": "GAR01",
  "date": "2026-12-01",
  "trips": [{
    "id": 1,
    "external_id": "V20261201001",
    "line_code": "L1020",
    "origin": "CBA",
    "destination": "GYN",
    "departure": "2026-12-01T20:00:00",
    "arrival": "2026-12-02T11:00:00",
    "status": "scheduled",
    "situation": "P",
    "allocation": null
  }]
}
```

Os horários são apresentados sem offset, no fuso da origem para a partida e no fuso do destino para a chegada. A ordem segue o instante cronológico de partida, armazenado em `TIMESTAMPTZ`, com desempate por `external_id`.

| Situação | Significado |
| --- | --- |
| `A` | Programada e alocada. `allocation` inclui matrícula numérica, nome do motorista e prefixo do veículo. |
| `P` | Programada e pendente. `allocation` é `null`. |
| `C` | Cancelada. `allocation` é `null`. |

Uma escala vazia retorna `200` com `trips: []`. Formato inválido de código ou data retorna `400 invalid_request`. Uma garagem inexistente retorna `404 garage_not_found`. Falhas do banco retornam `503 database_unavailable` quando a conexão está indisponível e `500 internal_error` em erros inesperados.

O store usa uma única consulta parametrizada, `DailySchedule`, para a escala e a exportação. O filtro usa o fuso do terminal de origem registrado no PostgreSQL. A apresentação usa os fusos carregados na inicialização. Se os fusos de uma viagem retornada divergirem dos carregados, a API retorna `500 internal_error`. A expressão `AT TIME ZONE` pode impedir o uso direto da parte temporal de `trips_garage_departure`. O PostgreSQL ainda pode aproveitar o índice para filtrar por garagem, conforme o plano escolhido.

## Exportação de largura fixa

`GET /garages/{code}/export?date=AAAA-MM-DD` usa o mesmo código, a mesma data local da partida e a mesma consulta e ordenação da escala JSON. As viagens canceladas continuam no arquivo. Os horários de partida e chegada usam, respectivamente, os fusos dos terminais de origem e destino. Os segundos são omitidos sem arredondar o minuto. O instante de geração no cabeçalho usa UTC.

```sh
curl -f -o GAR01_20261201.txt 'http://localhost:8080/garages/GAR01/export?date=2026-12-01'
```

Em caso de sucesso, a API retorna HTTP 200 com `Content-Type: text/plain; charset=us-ascii`, `Content-Disposition: attachment; filename="GAR01_20261201.txt"` e `Content-Length` em bytes. Cada registro tem **80 bytes ASCII imprimíveis**, seguido de **LF** (`0x0A`), inclusive o rodapé. O tamanho do arquivo é `81 × (N + 2)` bytes para `N` viagens. Campos numéricos são preenchidos com zeros à esquerda. Campos alfanuméricos são preenchidos com espaços à direita. Campos reservados contêm somente espaços ASCII.

| Registro | Posições | Largura | Conteúdo |
| --- | --- | ---: | --- |
| Cabeçalho | 1 | 1 | Tipo `1` |
| Cabeçalho | 2–7 | 6 | Código da garagem |
| Cabeçalho | 8–15 | 8 | Data da escala `YYYYMMDD` |
| Cabeçalho | 16–29 | 14 | Geração UTC `YYYYMMDDhhmmss` |
| Cabeçalho | 30–80 | 51 | Espaços reservados |
| Detalhe | 1 | 1 | Tipo `2` |
| Detalhe | 2–7 | 6 | Sequência começando em 1 |
| Detalhe | 8–19 | 12 | Identificador externo |
| Detalhe | 20–25 | 6 | Código da linha |
| Detalhe | 26–28 | 3 | Terminal de origem |
| Detalhe | 29–31 | 3 | Terminal de destino |
| Detalhe | 32–43 | 12 | Partida local `YYYYMMDDhhmm` |
| Detalhe | 44–55 | 12 | Chegada local `YYYYMMDDhhmm` |
| Detalhe | 56–63 | 8 | Matrícula do motorista |
| Detalhe | 64–69 | 6 | Prefixo do veículo |
| Detalhe | 70 | 1 | Situação `A`, `P` ou `C` |
| Detalhe | 71–80 | 10 | Espaços reservados |
| Rodapé | 1 | 1 | Tipo `9` |
| Rodapé | 2–7 | 6 | Quantidade de detalhes |
| Rodapé | 8–13 | 6 | Quantidade de canceladas |
| Rodapé | 14–19 | 6 | Quantidade de pendentes |
| Rodapé | 20–80 | 61 | Espaços reservados |

Viagens pendentes e canceladas usam `00000000` para a matrícula e seis espaços para o prefixo. Uma escala vazia gera somente cabeçalho e rodapé, com os totais zerados e **162 bytes**.

A API gera e valida o arquivo completo antes de enviar a resposta. Campo inválido, overflow, referência de fuso divergente ou valor fora do ASCII imprimível retorna erro JSON, sem arquivo parcial. Os testes verificam os campos por posição e usam um golden test de 405 bytes com uma viagem de cada situação.

## Verificações

```sh
gofmt -w cmd/api internal/httpapi internal/store internal/trip internal/export migrations
go mod tidy
go mod verify
go vet ./...
go build ./...
go test ./... -count=1
go test -race ./... -count=1
```

O `Makefile` oferece atalhos para as verificações e os serviços do Compose. Os testes de integração usam exclusivamente `TEST_DATABASE_URL` e são pulados quando a variável está ausente. Os testes de integridade e das factories aplicam apenas a versão 001. O teste do seed aplica as duas migrations em outro schema isolado e verifica rollback, reaplicação e preservação de dados operacionais. Inicie um banco de testes separado antes de executar a suíte.

```sh
docker compose --profile test up -d --wait postgres-test
export TEST_DATABASE_URL=postgresql://postgres:postgres@localhost:5433/trip_scheduler_test
go test -count=1 -v ./internal/httpapi
```

Em PowerShell, use `$env:TEST_DATABASE_URL = 'postgresql://postgres:postgres@localhost:5433/trip_scheduler_test'` para exportar a mesma variável. O banco de desenvolvimento usa volume persistente e o banco de teste usa armazenamento temporário no Compose. Sem Docker, crie um banco exclusivo para os testes com `createdb -h localhost -U postgres trip_scheduler_test` e use a porta do PostgreSQL local na URL. Defina `TEST_DATABASE_URL` antes de rodar as suítes completas acima para incluir os testes de integração.

As funções em `internal/httpapi/factory_test.go` geram garagens, motoristas, veículos e viagens com um número explícito por cenário. Passe números diferentes para gerar chaves distintas. Use a função de personalização para definir os campos que importam para o caso e o método `insert` para persistir com SQL parametrizado. A factory de viagem aceita a duração do descanso e calcula `restUntil` depois da personalização dos horários.

A configuração do Docker Compose passou com e sem o perfil `test`. Em um clone limpo, o build da imagem foi concluído, o PostgreSQL 16 ficou saudável e a API iniciou após aplicar automaticamente as migrations `001` e `002`. A conferência do seed confirmou 3 garagens, 6 terminais, 30 motoristas, 20 veículos e 60 viagens. `GET /health` retornou HTTP 200 com `{"status":"ok"}`.

Com PostgreSQL de teste separado, a suíte completa passou com `go test -count=1 ./...` e com `go test -race -count=1 ./...` em um container Linux com `CGO_ENABLED=1`. A cobertura global foi de **84,3% das instruções**, medida com `go test -coverpkg=./...` e consolidada com `go tool cover -func`.

No fluxo de demonstração isolado, as seis rotas retornaram HTTP 200. A exportação de uma viagem cancelada teve 243 bytes, com três registros de 80 bytes ASCII terminados em LF.

## Limitações e possíveis evoluções

- O escopo inclui logs estruturados. Autenticação, autorização, paginação, cadastro de referências, histórico de realocações, métricas e identificação da viagem que causou um conflito ficaram fora. Autenticação e autorização podem ser aplicadas na camada HTTP, e um histórico pode ser gravado na mesma transação que altera a alocação.
- Fusos de referência são carregados na inicialização, e a interpretação de horas locais repetidas em transições de horário de verão depende do Go. A mudança do descanso configurado se aplica às gravações futuras.
- A escala calcula a data local no banco e a exportação inteira fica em memória antes do envio. Se o volume crescer, meça o plano da consulta antes de ajustar o índice ou adotar geração em arquivo temporário para manter a validação antes do envio.

## Tempo registrado

A execução acumulada reportada até a implementação inicial da etapa 9 foi de aproximadamente 65 minutos. A revisão e as verificações da etapa 10 levaram aproximadamente 9 minutos de tempo transcorrido. O total do desafio, incluindo conversas, planejamento e bloqueios do ambiente, está pendente de consolidação.
