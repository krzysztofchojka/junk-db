<?php
/**
 * junk-db z hostingu, na którym nie można uruchomić własnego programu.
 * Potrzebne: PHP 7.4+ z curl. Klucz dostępu utworzysz w panelu.
 *
 *   $db = new JunkDB(getenv('JDB_KEY'));
 *   $rows = $db->query('select * from posts where id = ?', [5]);      // MariaDB: ?
 *   $rows = $db->query('select * from posts where id = $1', [5]);     // PostgreSQL: $1, $2…
 *   $r = $db->exec('insert into posts(title) values (?)', ['Cześć']); // $r['affected'], $r['insert_id']
 *   $db->transaction([['update a set x=x-1', []], ['update b set x=x+1', []]]); // wszystko albo nic
 */
class JunkDBException extends RuntimeException {}

class JunkDB
{
    private $urls;
    private $auth;
    private $curl;
    private $timeout;

    public function __construct(string $key, int $timeout = 30)
    {
        $raw = strncmp($key = trim($key), 'jdbc1.', 6) === 0 ? base64_decode(strtr(substr($key, 6), '-_', '+/')) : false;
        $k = $raw ? json_decode($raw, true) : null;
        if (empty($k['u']) || empty($k['i']) || empty($k['s'])) throw new JunkDBException('Nieprawidłowy klucz dostępu junk-db');
        foreach ($k['u'] as $u) {
            if (!preg_match('~^(https://|http://127\.0\.0\.1[:/])~', $u . '/')) throw new JunkDBException('Klucz zawiera adres bez szyfrowania');
        }
        $this->urls = $k['u'];
        $this->auth = 'Authorization: Bearer ' . $k['i'] . '.' . $k['s'];
        $this->timeout = $timeout;
    }

    /** Wiersze jako tablice asocjacyjne. */
    public function query(string $sql, array $params = []): array
    {
        $r = $this->send([[$sql, $params]])[0];
        $rows = [];
        foreach ($r['rows'] ?? [] as $row) {
            foreach ($row as $i => $v) if (is_array($v)) $row[$i] = base64_decode($v['base64']);
            $rows[] = array_combine($r['columns'], $row);
        }
        return $rows;
    }

    public function exec(string $sql, array $params = []): array
    {
        $r = $this->send([[$sql, $params]])[0];
        return ['affected' => $r['affected'], 'insert_id' => $r['insert_id'] ?? 0];
    }

    /** @param array $queries lista [sql, parametry] */
    public function transaction(array $queries): array
    {
        return $this->send($queries);
    }

    private function send(array $queries): array
    {
        $q = [];
        $safe = true; // czysty odczyt można powtórzyć na innym serwerze
        foreach ($queries as $x) {
            $safe = $safe && preg_match('/^\s*(select|show)\b(?!.*\b(into|for\s+update|nextval|setval)\b)/is', $x[0]);
            $p = array_map(function ($v) {
                return is_string($v) && !preg_match('//u', $v) ? ['base64' => base64_encode($v)] : $v;
            }, array_values($x[1] ?? []));
            $q[] = ['sql' => $x[0], 'params' => $p];
        }
        $body = json_encode(['queries' => $q], JSON_UNESCAPED_UNICODE | JSON_PRESERVE_ZERO_FRACTION);
        if ($body === false) throw new JunkDBException('Zapytania nie da się zapisać jako JSON: ' . json_last_error_msg());
        $last = '';
        foreach ($this->urls as $n => $url) {
            $c = $this->curl ?: ($this->curl = curl_init()); // jedno połączenie na wszystkie zapytania strony
            curl_setopt_array($c, [CURLOPT_URL => $url . '/-/v1/sql', CURLOPT_POST => true, CURLOPT_POSTFIELDS => $body, CURLOPT_RETURNTRANSFER => true,
                CURLOPT_HTTPHEADER => [$this->auth, 'Content-Type: application/json', 'Expect:'], CURLOPT_CONNECTTIMEOUT => 4, CURLOPT_TIMEOUT => $this->timeout]);
            $a = curl_exec($c);
            $e = curl_errno($c);
            $code = curl_getinfo($c, CURLINFO_RESPONSE_CODE);
            $j = $a === false ? null : json_decode($a, true);
            if (isset($j['results'])) {
                if ($n) array_unshift($this->urls, array_splice($this->urls, $n, 1)[0]); // działający na początek
                return $j['results'];
            }
            if (isset($j['error'])) throw new JunkDBException($j['error'], $code);
            $last = $a === false ? curl_error($c) : "HTTP $code";
            // 6, 7, 35: nie doszło do wysłania. Inaczej zapis mógł się już wykonać.
            if (!$safe && !in_array($e, [6, 7, 35], true) && !($e === 28 && curl_getinfo($c, CURLINFO_PRETRANSFER_TIME) == 0)) {
                throw new JunkDBException("Połączenie zerwane w trakcie zapisu ($last). Sprawdź, czy się wykonał.");
            }
        }
        throw new JunkDBException("Żaden serwer junk-db nie odpowiada ($last)");
    }
}
