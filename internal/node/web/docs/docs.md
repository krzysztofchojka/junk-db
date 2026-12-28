# junk-db: dokumentacja

## Zacznij tutaj

junk-db to zwykłe bazy danych: **PostgreSQL**, **MariaDB** (zgodna z MySQL) i **MongoDB**. Każda baza leży na co najmniej dwóch serwerach. Gdy jeden padnie, drugi przejmuje jego pracę sam, zwykle w kilkanaście sekund.

W aplikacji używasz tych samych bibliotek co zawsze. Nowe jest tylko to, **jak aplikacja dociera do bazy**. Wybierz swój przypadek:

| Gdzie działa aplikacja | Jak się łączyć |
|---|---|
| Na serwerze, który należy do sieci junk-db | [Bezpośrednio przez 127.0.0.1](#aplikacja-na-serwerze-junk-db) |
| Na innym serwerze, w kontenerze albo na Twoim komputerze | [Programem junk-db-connect](#aplikacja-poza-siecią-junk-db-connect), z kluczem |
| Na hostingu, gdzie nie uruchomisz programu, albo w funkcji serverless | [Naszą klasą dla PHP lub Node.js](#bez-programu-nasza-klasa), z kluczem |
| WordPress lub inna gotowa aplikacja na takim hostingu | [Przez publiczny port](#publiczny-port) |

Jeśli możesz wybierać, bierz sposób z góry tabeli: jest szybszy i działa z każdą biblioteką.

### Pierwsza baza w 3 krokach

1. W panelu otwórz **Bazy → Nowa baza**. Podaj nazwę, wybierz silnik i dwa serwery. Główny wybierz ten, który jest najbliżej aplikacji.
2. Poczekaj, aż karta bazy pokaże, że każdy zapis jest w dwóch miejscach.
3. Kliknij **Połącz aplikację** i skopiuj adres. Jeśli aplikacja działa poza siecią junk-db, kliknij **Dostęp z zewnątrz → Nowy klucz**.

W przykładach baza nazywa się `sklep`. Podstaw swoją nazwę, port i hasło z panelu.

## Jak to działa

- **Serwer główny** przyjmuje zapisy. Każda baza ma jeden taki serwer, a różne bazy mogą mieć różne.
- **Kopia** leży na innym serwerze i zmienia się razem z główną. W trybie bezpiecznym zapis jest potwierdzony dopiero wtedy, gdy mają go oba serwery. Gdy żadna kopia nie działa, główny pracuje sam, a panel to pokazuje.
- **Głosowanie** decyduje, kto jest główny. Dlatego w sieci są co najmniej trzy serwery: większość musi się zgodzić, że główny zniknął. Trzeci może być malutki i nie trzymać danych.
- **Adres się nie zmienia.** Aplikacja łączy się z lokalnym portem, a junk-db prowadzi połączenie szyfrowanym tunelem do serwera, który jest teraz główny.

Po awarii otwarte połączenia zrywają się, a nowe trafiają już do nowego głównego. Aplikacja musi więc umieć [połączyć się ponownie](#gdy-serwer-padnie).

### Dwa porty

Każda baza ma dwa porty obok siebie, na przykład:

| Port | Do czego |
|---|---|
| `15432` | zapis i odczyt, zawsze serwer główny |
| `15433` | tylko odczyt, z najbliższej kopii |

Port odczytu jest szybki, gdy główny jest daleko, ale może być o ułamek sekundy w tyle. Nie czytaj z niego tego, co aplikacja przed chwilą zapisała. Na początek wystarczy pierwszy port.

## Aplikacja na serwerze junk-db

Każdy serwer z danymi w sieci junk-db podaje **wszystkie** bazy pod `127.0.0.1`, także te, których sam nie trzyma. Skopiuj adres z **Bazy → Połącz aplikację**:

```
postgresql://sklep:HASŁO@127.0.0.1:15432/sklep?sslmode=disable
mysql://sklep:HASŁO@127.0.0.1:13306/sklep
mongodb://sklep:HASŁO@127.0.0.1:17017/sklep?directConnection=true&w=majority
```

Wklej go do ustawień aplikacji, na przykład do zmiennej `DATABASE_URL`, i przejdź do przykładów dla [Node.js](#nodejs) albo [PHP](#php). Szyfrowania nie włączaj: do `127.0.0.1` nie jest potrzebne, a między serwerami junk-db szyfruje sam.

Pisz `127.0.0.1`, a nie `localhost`. PHP i MySQL pod nazwą `localhost` szukają pliku gniazda zamiast portu.

## Aplikacja poza siecią: junk-db-connect

`junk-db-connect` to mały program, który stoi obok aplikacji i daje jej taki sam lokalny port jak wyżej. Łączy się przez zwykłe HTTPS (port 443), więc działa zza NAT-u i zapory, a po awarii sam przechodzi na inny serwer. Kod aplikacji jest identyczny jak na serwerze junk-db.

Najpierw utwórz klucz: **Bazy → Dostęp z zewnątrz → Nowy klucz**. Klucz zaczyna się od `jdbc1.`, zobaczysz go tylko raz i otwiera jedną bazę.

**Linux z systemd**, uruchom raz. Powstanie usługa, która wstaje razem z serwerem:

```sh
curl -fsSL https://github.com/krzysztofchojka/junk-db/releases/latest/download/connect.sh | sudo JDB_KEY=jdbc1.… sh -s sklep
```

**Mac, Windows i Linux bez instalacji:** pobierz program z [wydań](https://github.com/krzysztofchojka/junk-db/releases/latest) i uruchom go z kluczem:

```sh
JDB_KEY=jdbc1.… ./junk-db-connect-linux-amd64
```

W PowerShellu:

```powershell
$env:JDB_KEY="jdbc1.…"; .\junk-db-connect-windows-amd64.exe
```

Program wypisze porty. Gdy są zajęte, zmień je przez `-port 25432`.

**Docker:** `127.0.0.1` w kontenerze to sam kontener, a nie komputer. Uruchom `junk-db-connect` w tym samym kontenerze co aplikacja albo użyj `--network host`.

## Bez programu: nasza klasa

Gdy nie możesz uruchomić `junk-db-connect`, użyj klasy **JunkDB** dla PHP albo Node.js. To jeden plik bez dodatkowych paczek. Wysyła zapytania SQL przez HTTPS do serwera junk-db, a gdy ten nie odpowiada, próbuje następnego.

| | Klasa JunkDB | Bezpośrednio lub przez junk-db-connect |
|---|---|---|
| Co trzeba mieć | jeden plik i klucz | adres bazy; poza siecią także program i klucz |
| Silniki | PostgreSQL, MariaDB | wszystkie, także MongoDB |
| Biblioteki i ORM-y (PDO, Prisma, Laravel, Mongoose…) | nie | tak |
| Transakcje | lista zapytań wysłana naraz | dowolne |
| Szybkość | każde zapytanie to osobne żądanie HTTPS | jedno stałe połączenie |
| Limity | 25 s, 10 000 wierszy i 8 MB na żądanie | limity samej bazy |

Utwórz klucz tak samo: **Bazy → Dostęp z zewnątrz → Nowy klucz**. Trzymaj go w zmiennej środowiskowej `JDB_KEY`, a nie w kodzie. **Nigdy nie wysyłaj go do przeglądarki**: kto go ma, może zrobić z bazą wszystko.

Parametry zapisujesz jako `$1`, `$2` w PostgreSQL i `?` w MariaDB. Zawsze przekazuj dane parametrami, nigdy nie doklejaj ich do zapytania.

### Klasa w PHP

Wgraj plik obok swojego kodu. Potrzebne jest PHP 7.4 lub nowsze z rozszerzeniem curl.

[Pobierz junkdb.php](junkdb.php)

```php
<?php
require __DIR__ . '/junkdb.php';
$db = new JunkDB(getenv('JDB_KEY'));

$db->exec('create table if not exists notatki (id serial primary key, tekst text not null)');
$db->exec('insert into notatki (tekst) values ($1)', ['Pierwsza notatka']);

foreach ($db->query('select id, tekst from notatki where id > $1', [0]) as $n) {
    echo $n['id'] . ': ' . htmlspecialchars($n['tekst']) . "\n";
}

// Wszystko albo nic: gdy jedno zapytanie się nie uda, żadne nie zadziała.
$db->transaction([
    ['insert into notatki (tekst) values ($1)', ['Druga']],
    ['insert into notatki (tekst) values ($1)', ['Trzecia']],
]);
```

W MariaDB pisz `?` zamiast `$1` i `auto_increment` zamiast `serial`. Numer nowego wiersza zwraca tam `$db->exec(…)['insert_id']`. W PostgreSQL użyj `$db->query('insert … returning id', …)`.

Błędy, także błędy SQL, przychodzą jako wyjątek `JunkDBException`.

### Klasa w Node.js

Potrzebny jest Node 18 lub nowszy. Klasa działa też w Cloudflare Workers, Deno i Bun.

[Pobierz junkdb.mjs](junkdb.mjs)

```js
import {JunkDB} from './junkdb.mjs';
const db = new JunkDB(process.env.JDB_KEY);

await db.exec('create table if not exists notatki (id serial primary key, tekst text not null)');
const [nowa] = await db.query('insert into notatki (tekst) values ($1) returning id', ['Pierwsza notatka']);
console.log('zapisana pod numerem', nowa.id);

for (const n of await db.query('select id, tekst from notatki where id > $1', [0])) {
  console.log(n.id, n.tekst);
}

// Wszystko albo nic: gdy jedno zapytanie się nie uda, żadne nie zadziała.
await db.transaction([
  ['insert into notatki (tekst) values ($1)', ['Druga']],
  ['insert into notatki (tekst) values ($1)', ['Trzecia']],
]);
```

W MariaDB numer nowego wiersza zwraca `(await db.exec(…)).insertId`. Błędy przychodzą jako `JunkDBError`.

## Node.js

Te przykłady działają na serwerze junk-db i z `junk-db-connect`. Adres z panelu włóż do zmiennej `DATABASE_URL`.

### PostgreSQL

`npm install pg`

```js
import pg from 'pg';
const db = new pg.Pool({connectionString: process.env.DATABASE_URL, max: 10});
db.on('error', e => console.error('baza:', e.message)); // bez tego zerwane połączenie zatrzyma cały program

await db.query('create table if not exists notatki (id serial primary key, tekst text not null)');
const {rows: [nowa]} = await db.query('insert into notatki (tekst) values ($1) returning *', ['Cześć']);
console.log(nowa.id, nowa.tekst);

const {rows} = await db.query('select * from notatki order by id desc limit 10');
console.log(rows.length, 'ostatnich notatek');
await db.end(); // tylko w skrypcie; serwer WWW trzyma pulę cały czas
```

### MariaDB

`npm install mysql2`

```js
import mysql from 'mysql2/promise';
const db = mysql.createPool({uri: process.env.DATABASE_URL, connectionLimit: 10});

await db.execute('create table if not exists notatki (id int auto_increment primary key, tekst text not null)');
const [wynik] = await db.execute('insert into notatki (tekst) values (?)', ['Cześć']);
console.log('zapisana pod numerem', wynik.insertId);

const [rows] = await db.execute('select * from notatki order by id desc limit 10');
console.log(rows.length, 'ostatnich notatek');
await db.end(); // tylko w skrypcie; serwer WWW trzyma pulę cały czas
```

### MongoDB

`npm install mongodb`

```js
import {MongoClient} from 'mongodb';
const client = new MongoClient(process.env.DATABASE_URL);
const notatki = client.db().collection('notatki');

const {insertedId} = await notatki.insertOne({tekst: 'Cześć', dodana: new Date()});
console.log('zapisana pod numerem', insertedId);

console.log(await notatki.find().sort({_id: -1}).limit(10).toArray());
await client.close(); // tylko w skrypcie; serwer WWW trzyma połączenie cały czas
```

W Mongoose wystarczy `await mongoose.connect(process.env.DATABASE_URL)`. Zostaw w adresie `directConnection=true`, bo bez tego sterownik się nie połączy, i `w=majority`, bo inaczej awaria może zabrać ostatnie zapisy.

## PHP

Te przykłady działają na serwerze junk-db i z `junk-db-connect`. Na zwykłym hostingu użyj [naszej klasy](#bez-programu-nasza-klasa) albo [publicznego portu](#publiczny-port).

### PostgreSQL (PDO)

```php
<?php
$db = new PDO('pgsql:host=127.0.0.1;port=15432;dbname=sklep', 'sklep', getenv('DB_PASS'));
$db->setAttribute(PDO::ATTR_DEFAULT_FETCH_MODE, PDO::FETCH_ASSOC);

$db->exec('create table if not exists notatki (id serial primary key, tekst text not null)');
$q = $db->prepare('insert into notatki (tekst) values (?) returning id');
$q->execute(['Cześć']);
echo 'zapisana pod numerem ' . $q->fetchColumn() . "\n";

foreach ($db->query('select * from notatki order by id desc limit 10') as $n) echo $n['tekst'] . "\n";
```

### MariaDB (PDO)

```php
<?php
$db = new PDO('mysql:host=127.0.0.1;port=13306;dbname=sklep;charset=utf8mb4', 'sklep', getenv('DB_PASS'));
$db->setAttribute(PDO::ATTR_DEFAULT_FETCH_MODE, PDO::FETCH_ASSOC);

$db->exec('create table if not exists notatki (id int auto_increment primary key, tekst text not null)');
$q = $db->prepare('insert into notatki (tekst) values (?)');
$q->execute(['Cześć']);
echo 'zapisana pod numerem ' . $db->lastInsertId() . "\n";

foreach ($db->query('select * from notatki order by id desc limit 10') as $n) echo $n['tekst'] . "\n";
```

### Laravel i WordPress

Laravel, plik `.env` (dla PostgreSQL `DB_CONNECTION=pgsql` i port `15432`):

```
DB_CONNECTION=mysql
DB_HOST=127.0.0.1
DB_PORT=13306
DB_DATABASE=sklep
DB_USERNAME=sklep
DB_PASSWORD=HASŁO
```

WordPress na serwerze junk-db albo z `junk-db-connect`, plik `wp-config.php` (potrzebna jest baza MariaDB):

```php
define('DB_NAME', 'sklep');
define('DB_USER', 'sklep');
define('DB_PASSWORD', 'HASŁO');
define('DB_HOST', '127.0.0.1:13306');
```

## Publiczny port

Dla WordPressa i innych gotowych aplikacji na hostingu, gdzie nie uruchomisz programu. Baza jest wtedy widoczna w internecie, ale tylko dla podanych adresów IP i tylko przez TLS.

1. Otwórz **Bazy → Dostęp z zewnątrz → Wystaw na serwerze**. Serwer musi mieć publiczny adres IP albo przekierowany port.
2. Podaj adres IP hostingu, z którego łączy się aplikacja, i otwórz ten port w zaporze serwera.
3. Kliknij **Jak się połączyć**. Dostaniesz gotowe ustawienia i plik certyfikatu.

Wystaw bazę na dwóch serwerach, żeby awaria jednego nie odcięła aplikacji. Sterowniki PostgreSQL same przejdą na drugi adres. W MariaDB i MongoDB aplikacja musi spróbować go sama.

## Gdy serwer padnie

Przełączenie zaplanowane w panelu trwa kilka sekund, a po nagłej awarii zwykle kilkanaście. W tym czasie zapytania kończą się błędem albo czekają. Potem działa ten sam adres. Aplikacja powinna spróbować ponownie, zamiast od razu pokazywać błąd:

```js
// SQL z błędem nie zadziała także za drugim razem, więc powtarzamy tylko zerwane połączenia.
const zerwane = e => !(e.severity || e.sqlState) || /^(08|57P|25006)/.test(e.code) || [1053, 1290, 1927].includes(e.errno);

async function ponawiaj(zapytanie, sekund = 40) {
  for (const koniec = Date.now() + sekund * 1000; ;) {
    try { return await zapytanie(); } catch (e) {
      if (!zerwane(e) || Date.now() > koniec) throw e;
      await new Promise(ok => setTimeout(ok, 1000));
    }
  }
}

const {rows} = await ponawiaj(() => db.query('select * from notatki'));
```

W PHP każde wejście na stronę zwykle łączy się od nowa, więc najczęściej wystarczy ponawiać samo łączenie:

```php
function polacz(string $dsn, string $user, string $pass, int $sekund = 20): PDO {
    for ($koniec = time() + $sekund; ; sleep(1)) {
        try { return new PDO($dsn, $user, $pass); } catch (PDOException $e) {
            if (time() > $koniec) throw $e;
        }
    }
}
```

**Uwaga na zapisy.** Gdy połączenie zerwie się w trakcie zapisu, nie wiadomo, czy zdążył się wykonać. Powtórzenie może dodać wiersz drugi raz. Najprościej nadać wierszowi identyfikator w aplikacji (`crypto.randomUUID()`) i zapisywać go tak, by powtórka nic nie zmieniała:

```sql
insert into zamowienia (id, kwota) values ($1, $2) on conflict (id) do nothing;   -- PostgreSQL
insert ignore into zamowienia (id, kwota) values (?, ?);                          -- MariaDB
```

Nasza klasa też nie powtarza zapisu, którego los jest nieznany: zgłasza błąd „Połączenie zerwane w trakcie zapisu”. Odczyty powtarza sama.

## Inny język: zwykłe HTTP

Klasa JunkDB korzysta z prostego API, którego możesz użyć w każdym języku. Działa dla PostgreSQL i MariaDB:

```sh
curl https://s1.db.example.com/-/v1/sql \
  -H "Authorization: Bearer ID.SEKRET" -H "Content-Type: application/json" \
  -d '{"queries":[{"sql":"select * from notatki where id = $1","params":[5]}]}'
```

```json
{"results": [{"columns": ["id", "tekst"], "rows": [[5, "Cześć"]], "affected": 1}]}
```

- Klucz po `jdbc1.` to JSON zapisany w base64url. Pole `u` zawiera listę adresów serwerów, a `i` oraz `s` to `ID` i `SEKRET`.
- Kilka zapytań w `queries` to jedna transakcja.
- Dane binarne wyglądają tak: `{"base64": "…"}`.
- Błąd ma postać `{"error": "…"}` i kod HTTP inny niż 200.
- Gdy serwer nie odpowiada, spróbuj następnego adresu z listy `u`.

## Gdy coś nie działa

| Objaw | Co sprawdzić |
|---|---|
| `ECONNREFUSED 127.0.0.1` | Na tym komputerze nie działa junk-db ani `junk-db-connect`, albo port jest inny niż w panelu. W kontenerze zobacz uwagę o Dockerze. |
| `No such file or directory` w PHP | Wpisz `127.0.0.1` zamiast `localhost`. |
| Klucz nieprawidłowy albo usunięty | Skopiuj cały klucz razem z `jdbc1.` albo utwórz nowy. Starego nie da się odczytać. |
| `read-only transaction` albo `read-only` | Aplikacja zapisuje przez port odczytu. Użyj niższego z dwóch portów. |
| Brak dopiero co zapisanych danych | Czytasz z portu odczytu. Czytaj z portu głównego. |
| MongoDB: `Server selection timed out` | W adresie brakuje `directConnection=true`. |
| Zapytania są wolne | Główny jest daleko od aplikacji. W panelu przełącz bazę na bliższy serwer. |
| Zapisy stoją | Zobacz zakładkę Serwery. Bez większości działających serwerów zapisy są wstrzymane, żeby nie powstały dwie wersje bazy. |

## Zasady

- Hasło bazy i klucz trzymaj w zmiennych środowiskowych albo w pliku poza repozytorium.
- Dla każdej aplikacji utwórz osobny klucz. Gdy jeden wycieknie, usuniesz tylko jego, a połączenia zerwą się w kilka sekund.
- Kopia na drugim serwerze to **nie** backup: skasowana tabela znika w obu miejscach. Ustaw miejsce na kopie w zakładce Backupy.
