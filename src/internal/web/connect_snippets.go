// This file holds the Connect page's snippets: for each language, framework
// and tool, the install line, a minimal connect + SET/GET program, framework
// configuration and a cluster variant, filled with the server's address.
//
// Each snippet follows the library and version of the runnable project in
// examples/<lang> (and its guide in docs/getting-started), so a snippet and
// its example never disagree. No snippet contains a password: they all read
// DISTCACHE_PASSWORD from the environment, and leave auth out entirely when
// the server has no password.

package web

import (
	"path"
	"strconv"
	"strings"
)

// connLang is one panel of the Connect page.
type connLang struct {
	ID      string // picker id, also ?lang= and the localStorage value
	Name    string // picker label
	Group   string // picker heading
	Library string // client library and version the snippets use
	Example string // GitHub URL of the runnable example; "" for none
	Blocks  []connBlock
	// Cluster is the cluster-client variant; nil when the panel has none.
	Cluster *connBlock
	// ClusterNote explains the cluster variant (or why none is needed).
	ClusterNote string
}

// connBlock is one copyable code block.
type connBlock struct {
	ID    string // element id, set by connLangs
	Title string // e.g. "Install", "Connect, SET and GET"
	File  string // file name the code belongs in, "" when none
	Code  string
	// Lang is the code's language for the label strip and the highlighter
	// (static/highlight.js): "go", "shell", "conf" and so on. connLangs
	// fills it when a block leaves it empty; "" shows plain text.
	Lang string
}

// langLabels names each highlighter language in the code block's strip.
var langLabels = map[string]string{
	"go": "Go", "java": "Java", "kotlin": "Kotlin", "python": "Python", "js": "JavaScript",
	"php": "PHP", "ruby": "Ruby", "rust": "Rust", "csharp": "C#", "shell": "Shell",
	"redis": "Commands", "conf": "Config", "xml": "XML", "json": "JSON", "yaml": "YAML",
	"dockerfile": "Dockerfile",
}

// LangLabel returns the language name shown in the block's strip, or "".
func (b connBlock) LangLabel() string { return langLabels[b.Lang] }

// panelLangs is the code language of each panel's program blocks.
var panelLangs = map[string]string{
	"go": "go", "java": "java", "kotlin": "kotlin", "python": "python", "node": "js",
	"php": "php", "ruby": "ruby", "rust": "rust", "csharp": "csharp",
	"spring-boot": "java", "laravel": "php", "rails": "ruby", "aspnet-core": "csharp",
	"cli": "shell", "docker": "shell",
}

// fileLangs maps a file name's extension to its code language.
var fileLangs = map[string]string{
	".go": "go", ".java": "java", ".kt": "kotlin", ".kts": "kotlin", ".py": "python",
	".mjs": "js", ".js": "js", ".ts": "js", ".php": "php", ".rb": "ruby", ".rs": "rust",
	".cs": "csharp", ".xml": "xml", ".json": "json", ".properties": "conf", ".env": "conf",
	".conf": "conf", ".yml": "yaml", ".yaml": "yaml",
}

// blockLang works out a block's language: its file's extension, the shell
// for an install line without a file, else the panel's language.
func blockLang(panel string, b connBlock) string {
	if b.Lang != "" {
		return b.Lang
	}
	if b.File != "" {
		if l, ok := fileLangs[path.Ext(b.File)]; ok {
			return l
		}
	}
	if strings.HasPrefix(b.Title, "Install") {
		return "shell"
	}
	return panelLangs[panel]
}

// exampleBase is the GitHub folder holding the runnable examples.
const exampleBase = "https://github.com/rabbicse/distcache/tree/master/"

// codeSkip marks a line that codeLines drops; see codeIf.
const codeSkip = "\x00"

// codeIf returns s when cond holds and a line that codeLines drops otherwise.
func codeIf(cond bool, s string) string {
	if cond {
		return s
	}
	return codeSkip
}

// codeLines joins code lines with newlines, dropping the ones codeIf skipped.
func codeLines(ls ...string) string {
	out := make([]string, 0, len(ls))
	for _, l := range ls {
		if l != codeSkip {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// connLangs returns every panel, filled for t, in picker order.
func connLangs(t connTarget) []connLang {
	langs := []connLang{
		goLang(t), javaLang(t), kotlinLang(t), pythonLang(t), nodeLang(t),
		phpLang(t), rubyLang(t), rustLang(t), csharpLang(t),
		springLang(t), laravelLang(t), railsLang(t), aspnetLang(t),
		cliLang(t), dockerLang(t),
	}
	for i := range langs {
		l := &langs[i]
		for j := range l.Blocks {
			l.Blocks[j].ID = "snip-" + l.ID + "-" + strconv.Itoa(j)
			l.Blocks[j].Lang = blockLang(l.ID, l.Blocks[j])
		}
		if l.Cluster != nil {
			l.Cluster.ID = "snip-" + l.ID + "-cluster"
			l.Cluster.Lang = blockLang(l.ID, *l.Cluster)
		}
	}
	return langs
}

func goLang(t connTarget) connLang {
	auth, user := t.Auth, t.User != ""
	opts := func(addrLine string) []string {
		return []string{
			addrLine,
			codeIf(user, `		Username: "`+t.User+`",`),
			codeIf(auth, `		Password: os.Getenv("DISTCACHE_PASSWORD"),`),
		}
	}
	code := append([]string{
		"package main",
		"",
		"import (",
		`	"context"`,
		`	"fmt"`,
		codeIf(auth, `	"os"`),
		`	"time"`,
		"",
		`	"github.com/redis/go-redis/v9"`,
		")",
		"",
		"func main() {",
		"	ctx := context.Background()",
		"	rdb := redis.NewClient(&redis.Options{",
	}, opts(`		Addr:     "`+t.Addr()+`",`)...)
	code = append(code,
		"	})",
		"	defer rdb.Close()",
		"",
		`	if err := rdb.Set(ctx, "greeting", "hello", 10*time.Second).Err(); err != nil {`,
		"		panic(err)",
		"	}",
		`	val, err := rdb.Get(ctx, "greeting").Result()`,
		"	fmt.Println(val, err)",
		"}",
	)
	cluster := append([]string{
		"rdb := redis.NewClusterClient(&redis.ClusterOptions{",
	}, opts(`		Addrs:    []string{"`+t.Addr()+`"},`)...)
	cluster = append(cluster, "})", `rdb.Set(ctx, "greeting", "hello", 10*time.Second)`)
	for i := range cluster {
		cluster[i] = strings.TrimPrefix(cluster[i], "\t")
	}
	return connLang{
		ID: "go", Name: "Go", Group: "Languages", Library: "go-redis v9", Example: exampleBase + "examples/go",
		Blocks: []connBlock{
			{Title: "Install the client", Code: "go get github.com/redis/go-redis/v9"},
			{Title: "Connect, write a key, read it back", File: "main.go", Code: codeLines(code...)},
		},
		Cluster:     &connBlock{Title: "Cluster client", Code: codeLines(cluster...)},
		ClusterNote: "Give the cluster client any one node. It reads the slot map from there and follows redirections.",
	}
}

func javaLang(t connTarget) connLang {
	auth, user := t.Auth, t.User != ""
	port := t.PortText()
	pool := `    try (JedisPool pool = new JedisPool("` + t.Host + `", ` + port + `);`
	switch {
	case auth && user:
		pool = `    try (JedisPool pool = new JedisPool(new JedisPoolConfig(), "` + t.Host + `", ` + port + `, 2000, "` + t.User + `", password);`
	case auth:
		pool = `    try (JedisPool pool = new JedisPool(new JedisPoolConfig(), "` + t.Host + `", ` + port + `, 2000, password);`
	}
	code := codeLines(
		"import redis.clients.jedis.Jedis;",
		"import redis.clients.jedis.JedisPool;",
		codeIf(auth, "import redis.clients.jedis.JedisPoolConfig;"),
		"",
		"public class App {",
		"  public static void main(String[] args) {",
		codeIf(auth, `    String password = System.getenv("DISTCACHE_PASSWORD");`),
		pool,
		"        Jedis r = pool.getResource()) {",
		`      r.setex("greeting", 10, "hello"); // expires in 10 seconds`,
		`      System.out.println(r.get("greeting"));`,
		"    }",
		"  }",
		"}",
	)
	newCluster := `try (JedisCluster cluster = new JedisCluster(new HostAndPort("` + t.Host + `", ` + port + `))) {`
	if auth {
		newCluster = `try (JedisCluster cluster = new JedisCluster(Set.of(new HostAndPort("` + t.Host + `", ` + port + `)), config)) {`
	}
	cluster := codeLines(
		codeIf(auth, "import java.util.Set;"),
		codeIf(auth, "import redis.clients.jedis.DefaultJedisClientConfig;"),
		"import redis.clients.jedis.HostAndPort;",
		codeIf(auth, "import redis.clients.jedis.JedisClientConfig;"),
		"import redis.clients.jedis.JedisCluster;",
		"",
		codeIf(auth, "JedisClientConfig config = DefaultJedisClientConfig.builder()"),
		codeIf(auth && user, `    .user("`+t.User+`")`),
		codeIf(auth, `    .password(System.getenv("DISTCACHE_PASSWORD"))`),
		codeIf(auth, "    .build();"),
		newCluster,
		`  cluster.setex("greeting", 10, "hello");`,
		`  System.out.println(cluster.get("greeting"));`,
		"}",
	)
	return connLang{
		ID: "java", Name: "Java", Group: "Languages", Library: "Jedis 5", Example: exampleBase + "examples/java",
		Blocks: []connBlock{
			{Title: "Add the dependency (Maven)", File: "pom.xml", Code: codeLines(
				"<dependency>",
				"  <groupId>redis.clients</groupId>",
				"  <artifactId>jedis</artifactId>",
				"  <version>5.2.0</version>",
				"</dependency>",
			)},
			{Title: "Connect, write a key, read it back", File: "App.java", Code: code},
		},
		Cluster:     &connBlock{Title: "Cluster client", Code: cluster},
		ClusterNote: "Give JedisCluster one node; it reads the slot map from that node.",
	}
}

func kotlinLang(t connTarget) connLang {
	auth, user := t.Auth, t.User != ""
	authLine := codeIf(auth, `        .apply { if (!password.isNullOrEmpty()) withPassword(password) }`)
	if auth && user {
		authLine = `        .apply { if (!password.isNullOrEmpty()) withAuthentication("` + t.User + `", password) }`
	}
	uri := []string{
		codeIf(auth, `    val password = System.getenv("DISTCACHE_PASSWORD")`),
		"    val uri = RedisURI.builder()",
		`        .withHost("` + t.Host + `")`,
		"        .withPort(" + t.PortText() + ")",
		authLine,
		"        .build()",
	}
	code := append([]string{
		"import io.lettuce.core.ExperimentalLettuceCoroutinesApi",
		"import io.lettuce.core.RedisClient",
		"import io.lettuce.core.RedisURI",
		"import io.lettuce.core.SetArgs",
		"import io.lettuce.core.api.coroutines",
		"import kotlinx.coroutines.runBlocking",
		"",
		"@OptIn(ExperimentalLettuceCoroutinesApi::class)",
		"fun main() = runBlocking {",
	}, uri...)
	code = append(code,
		"    val client = RedisClient.create(uri)",
		"    val connection = client.connect()",
		"    val redis = connection.coroutines()",
		`    redis.set("greeting", "hello", SetArgs.Builder.ex(10)) // expires in 10 seconds`,
		`    println(redis.get("greeting"))`,
		"    connection.close()",
		"    client.shutdown()",
		"}",
	)
	return connLang{
		ID: "kotlin", Name: "Kotlin", Group: "Languages", Library: "Lettuce 7.9 (coroutines)", Example: exampleBase + "examples/kotlin",
		Blocks: []connBlock{
			{Title: "Add the dependencies (Gradle)", File: "build.gradle.kts", Code: codeLines(
				"dependencies {",
				`    implementation("io.lettuce:lettuce-core:7.9.0.RELEASE")`,
				`    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.11.0")`,
				`    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-reactive:1.11.0")`,
				"}",
			)},
			{Title: "Connect, write a key, read it back", File: "Main.kt", Code: codeLines(code...)},
		},
		Cluster: &connBlock{Title: "Cluster client", Code: codeLines(
			"import io.lettuce.core.cluster.RedisClusterClient",
			"import io.lettuce.core.cluster.api.coroutines",
			"",
			"// Build uri as above, then:",
			"val client = RedisClusterClient.create(uri)",
			"val redis = client.connect().coroutines()",
		)},
		ClusterNote: "RedisClusterClient takes the same RedisURI as above and finds the other nodes by itself.",
	}
}

func pythonLang(t connTarget) connLang {
	auth, user := t.Auth, t.User != ""
	args := func(indent string) []string {
		return []string{
			indent + `host="` + t.Host + `",`,
			indent + "port=" + t.PortText() + ",",
			codeIf(user, indent+`username="`+t.User+`",`),
			codeIf(auth, indent+`password=os.environ.get("DISTCACHE_PASSWORD"),`),
			indent + "decode_responses=True,  # str instead of bytes",
		}
	}
	code := append([]string{
		codeIf(auth, "import os"),
		codeIf(auth, ""),
		"import redis",
		"",
		"r = redis.Redis(",
	}, args("    ")...)
	code = append(code,
		")",
		`r.set("greeting", "hello", ex=10)  # expires in 10 seconds`,
		`print(r.get("greeting"))`,
	)
	cluster := append([]string{
		"from redis.cluster import RedisCluster",
		"",
		"rc = RedisCluster(",
	}, args("    ")...)
	cluster = append(cluster, ")", `rc.set("greeting", "hello", ex=10)`)
	return connLang{
		ID: "python", Name: "Python", Group: "Languages", Library: "redis-py 5", Example: exampleBase + "examples/python",
		Blocks: []connBlock{
			{Title: "Install the client", Code: "pip install redis"},
			{Title: "Connect, write a key, read it back", File: "main.py", Code: codeLines(code...)},
		},
		Cluster:     &connBlock{Title: "Cluster client", Code: codeLines(cluster...)},
		ClusterNote: "RedisCluster needs only one node; it finds the rest.",
	}
}

func nodeLang(t connTarget) connLang {
	auth, user := t.Auth, t.User != ""
	code := codeLines(
		`import Redis from "ioredis";`,
		"",
		"const r = new Redis({",
		`  host: "`+t.Host+`",`,
		"  port: "+t.PortText()+",",
		codeIf(user, `  username: "`+t.User+`",`),
		codeIf(auth, "  password: process.env.DISTCACHE_PASSWORD,"),
		"});",
		`await r.set("greeting", "hello", "EX", 10); // expires in 10 seconds`,
		`console.log(await r.get("greeting"));`,
		"r.disconnect();",
	)
	redisOpts := ""
	switch {
	case auth && user:
		redisOpts = `{ redisOptions: { username: "` + t.User + `", password: process.env.DISTCACHE_PASSWORD } }`
	case auth:
		redisOpts = "{ redisOptions: { password: process.env.DISTCACHE_PASSWORD } }"
	}
	cluster := codeLines(
		`import Redis from "ioredis";`,
		"",
		codeIf(redisOpts == "", `const c = new Redis.Cluster([{ host: "`+t.Host+`", port: `+t.PortText()+` }]);`),
		codeIf(redisOpts != "", `const c = new Redis.Cluster([{ host: "`+t.Host+`", port: `+t.PortText()+` }],`),
		codeIf(redisOpts != "", "  "+redisOpts+");"),
		`await c.set("greeting", "hello", "EX", 10);`,
	)
	return connLang{
		ID: "node", Name: "Node.js", Group: "Languages", Library: "ioredis 5", Example: exampleBase + "examples/node",
		Blocks: []connBlock{
			{Title: "Install the client", Code: "npm install ioredis"},
			{Title: "Connect, write a key, read it back", File: "main.mjs", Code: code},
		},
		Cluster:     &connBlock{Title: "Cluster client", Code: cluster},
		ClusterNote: "Redis.Cluster starts from one node and follows the slot map from there.",
	}
}

func phpLang(t connTarget) connLang {
	auth, user := t.Auth, t.User != ""
	code := codeLines(
		"<?php",
		"require __DIR__ . '/vendor/autoload.php';",
		"",
		"$redis = new Predis\\Client([",
		"    'scheme'   => 'tcp',",
		"    'host'     => '"+t.Host+"',",
		"    'port'     => "+t.PortText()+",",
		codeIf(user, "    'username' => '"+t.User+"',"),
		codeIf(auth, "    'password' => getenv('DISTCACHE_PASSWORD') ?: null,"),
		"]);",
		"$redis->set('greeting', 'hello', 'EX', 10); // expires in 10 seconds",
		"echo $redis->get('greeting'), PHP_EOL;",
	)
	params := ""
	switch {
	case auth && user:
		params = ", 'parameters' => ['username' => '" + t.User + "', 'password' => getenv('DISTCACHE_PASSWORD') ?: null]"
	case auth:
		params = ", 'parameters' => ['password' => getenv('DISTCACHE_PASSWORD') ?: null]"
	}
	cluster := codeLines(
		"$redis = new Predis\\Client(",
		"    ['tcp://"+t.Addr()+"'],",
		"    ['cluster' => 'redis'"+params+"]",
		");",
		"$redis->set('greeting', 'hello', 'EX', 10);",
	)
	return connLang{
		ID: "php", Name: "PHP", Group: "Languages", Library: "Predis 3", Example: exampleBase + "examples/php",
		Blocks: []connBlock{
			{Title: "Install the client", Code: "composer require predis/predis"},
			{Title: "Connect, write a key, read it back", File: "main.php", Code: code},
		},
		Cluster:     &connBlock{Title: "Cluster client", Code: cluster},
		ClusterNote: "With 'cluster' => 'redis', Predis asks the node for the slot map.",
	}
}

func rubyLang(t connTarget) connLang {
	auth, user := t.Auth, t.User != ""
	extra := ""
	if user {
		extra += `, username: "` + t.User + `"`
	}
	if auth {
		extra += `, password: ENV["DISTCACHE_PASSWORD"]`
	}
	code := codeLines(
		`require "redis"`,
		"",
		`redis = Redis.new(host: "`+t.Host+`", port: `+t.PortText()+extra+")",
		`redis.set("greeting", "hello", ex: 10) # expires in 10 seconds`,
		`puts redis.get("greeting")`,
	)
	cluster := codeLines(
		`require "redis-clustering"`,
		"",
		`redis = Redis::Cluster.new(nodes: ["redis://`+t.Addr()+`"]`+extra+")",
		`redis.set("greeting", "hello", ex: 10)`,
	)
	return connLang{
		ID: "ruby", Name: "Ruby", Group: "Languages", Library: "redis-rb 6", Example: exampleBase + "examples/ruby",
		Blocks: []connBlock{
			{Title: "Install the client", Code: "bundle add redis"},
			{Title: "Connect, write a key, read it back", File: "main.rb", Code: code},
		},
		Cluster:     &connBlock{Title: "Cluster client (bundle add redis-clustering)", Code: cluster},
		ClusterNote: "Since redis-rb 5 the cluster client lives in its own gem, redis-clustering.",
	}
}

func rustLang(t connTarget) connLang {
	auth := t.Auth
	userPart := ""
	if t.User != "" {
		userPart = t.User
	}
	plain := "redis://" + t.URLHost() + ":" + t.PortText()
	withPw := "redis://" + userPart + ":{pw}@" + t.URLHost() + ":" + t.PortText()
	urlLines := []string{`    let url = "` + plain + `".to_string();`}
	if auth {
		urlLines = []string{
			"    // A password with @ / : must be percent-encoded in the URL.",
			`    let url = match std::env::var("DISTCACHE_PASSWORD") {`,
			`        Ok(pw) if !pw.is_empty() => format!("` + withPw + `"),`,
			`        _ => "` + plain + `".to_string(),`,
			"    };",
		}
	}
	code := append([]string{
		"use redis::AsyncCommands;",
		"",
		"#[tokio::main]",
		"async fn main() -> redis::RedisResult<()> {",
	}, urlLines...)
	code = append(code,
		"    let client = redis::Client::open(url)?;",
		"    let mut con = client.get_multiplexed_async_connection().await?;",
		`    let _: () = con.set_ex("greeting", "hello", 10).await?; // 10 seconds`,
		`    let v: String = con.get("greeting").await?;`,
		`    println!("{v}");`,
		"    Ok(())",
		"}",
	)
	return connLang{
		ID: "rust", Name: "Rust", Group: "Languages", Library: "redis-rs 1 (tokio)", Example: exampleBase + "examples/rust",
		Blocks: []connBlock{
			{Title: "Install the client", Code: codeLines(
				"cargo add redis --features tokio-comp,aio",
				"cargo add tokio --features rt-multi-thread,macros",
			)},
			{Title: "Connect, write a key, read it back", File: "src/main.rs", Code: codeLines(code...)},
		},
		Cluster: &connBlock{Title: "Cluster client (cargo add redis --features tokio-comp,cluster-async)", Code: codeLines(
			"// Build url as above, then:",
			"let client = redis::cluster::ClusterClient::new(vec![url])?;",
			"let mut con = client.get_async_connection().await?;",
			`let _: () = con.set_ex("greeting", "hello", 10).await?;`,
		)},
		ClusterNote: "The cluster client needs the cluster-async feature and the URL of one node.",
	}
}

// seOptions returns the StackExchange.Redis ConfigurationOptions lines for
// C# and ASP.NET Core; pw is the expression that reads the password.
func seOptions(t connTarget, endpoint, pw string) []string {
	return []string{
		"var options = new ConfigurationOptions",
		"{",
		"    EndPoints = { " + endpoint + " },",
		codeIf(t.User != "", `    User = "`+t.User+`",`),
		codeIf(t.Auth, "    Password = "+pw+", // null means no password"),
		"};",
	}
}

// seClusterNote is the cluster note for StackExchange.Redis panels.
const seClusterNote = "StackExchange.Redis notices a cluster by itself, so the same code works. List more than one node in EndPoints so it can still start when one node is down."

func csharpLang(t connTarget) connLang {
	code := append([]string{"using StackExchange.Redis;", ""},
		seOptions(t, `"`+t.Addr()+`"`, `Environment.GetEnvironmentVariable("DISTCACHE_PASSWORD")`)...)
	code = append(code,
		"using var mux = await ConnectionMultiplexer.ConnectAsync(options);",
		"var db = mux.GetDatabase();",
		`await db.StringSetAsync("greeting", "hello", TimeSpan.FromSeconds(10));`,
		`Console.WriteLine(await db.StringGetAsync("greeting"));`,
	)
	return connLang{
		ID: "csharp", Name: "C#", Group: "Languages", Library: "StackExchange.Redis 3", Example: exampleBase + "examples/csharp",
		Blocks: []connBlock{
			{Title: "Install the client", Code: "dotnet add package StackExchange.Redis"},
			{Title: "Connect, write a key, read it back", File: "Program.cs", Code: codeLines(code...)},
		},
		ClusterNote: seClusterNote,
	}
}

func springLang(t connTarget) connLang {
	auth, user := t.Auth, t.User != ""
	props := codeLines(
		"spring.data.redis.host="+t.Host,
		"spring.data.redis.port="+t.PortText(),
		codeIf(user, "spring.data.redis.username="+t.User),
		codeIf(auth, "spring.data.redis.password=${DISTCACHE_PASSWORD:}"),
		"",
		"spring.cache.type=redis",
		"spring.cache.redis.time-to-live=60s",
	)
	return connLang{
		ID: "spring-boot", Name: "Spring Boot", Group: "Frameworks", Library: "Spring Data Redis (Lettuce), Spring Boot 4", Example: exampleBase + "examples/spring-boot",
		Blocks: []connBlock{
			{Title: "Add the dependencies (Maven)", File: "pom.xml", Code: codeLines(
				"<dependency>",
				"  <groupId>org.springframework.boot</groupId>",
				"  <artifactId>spring-boot-starter-data-redis</artifactId>",
				"</dependency>",
				"<dependency>",
				"  <groupId>org.springframework.boot</groupId>",
				"  <artifactId>spring-boot-starter-cache</artifactId>",
				"</dependency>",
			)},
			{Title: "Point it at this server", File: "src/main/resources/application.properties", Code: props},
			{Title: "Write a key, read it back", File: "Greeter.java", Code: codeLines(
				"import java.time.Duration;",
				"import org.springframework.data.redis.core.StringRedisTemplate;",
				"import org.springframework.stereotype.Service;",
				"",
				"@Service",
				"public class Greeter {",
				"  private final StringRedisTemplate redis;",
				"",
				"  public Greeter(StringRedisTemplate redis) { this.redis = redis; }",
				"",
				"  public String greet() {",
				`    redis.opsForValue().set("greeting", "hello", Duration.ofSeconds(10));`,
				`    return redis.opsForValue().get("greeting");`,
				"  }",
				"}",
			)},
		},
		Cluster: &connBlock{Title: "Cluster configuration", File: "application.properties", Code: codeLines(
			"# Replaces spring.data.redis.host and port",
			"spring.data.redis.cluster.nodes="+t.Addr(),
			codeIf(user, "spring.data.redis.username="+t.User),
			codeIf(auth, "spring.data.redis.password=${DISTCACHE_PASSWORD:}"),
		)},
		ClusterNote: "Setting cluster.nodes switches Spring to its cluster connection.",
	}
}

func laravelLang(t connTarget) connLang {
	auth, user := t.Auth, t.User != ""
	env := codeLines(
		"REDIS_CLIENT=predis",
		"REDIS_HOST="+t.Host,
		"REDIS_PORT="+t.PortText(),
		codeIf(user, "REDIS_USERNAME="+t.User),
		codeIf(auth, `REDIS_PASSWORD="${DISTCACHE_PASSWORD}"`),
		"",
		"CACHE_STORE=redis",
		"SESSION_DRIVER=redis",
		"QUEUE_CONNECTION=redis",
	)
	clusterNode := "            ['host' => '" + t.Host + "', 'port' => " + t.PortText()
	if user {
		clusterNode += ", 'username' => '" + t.User + "'"
	}
	if auth {
		clusterNode += ", 'password' => env('DISTCACHE_PASSWORD')"
	}
	clusterNode += "],"
	return connLang{
		ID: "laravel", Name: "Laravel", Group: "Frameworks", Library: "Predis 3, Laravel 13", Example: exampleBase + "examples/laravel",
		Blocks: []connBlock{
			{Title: "Install the client", Code: "composer require predis/predis"},
			{Title: "Point it at this server", File: ".env", Code: env},
			{Title: "Write a key, read it back", Code: codeLines(
				"use Illuminate\\Support\\Facades\\Cache;",
				"",
				"Cache::put('greeting', 'hello', 10); // expires in 10 seconds",
				"$value = Cache::get('greeting');",
			)},
		},
		Cluster: &connBlock{Title: "Cluster configuration", File: "config/database.php", Code: codeLines(
			"'redis' => [",
			"    'client' => env('REDIS_CLIENT', 'predis'),",
			"    'options' => ['cluster' => 'redis'],",
			"    'clusters' => [",
			"        'default' => [",
			clusterNode,
			"        ],",
			"    ],",
			"],",
			"// .env: REDIS_CACHE_CONNECTION=default",
		)},
		ClusterNote: "Laravel uses the connection in 'clusters' that has the same name, so point the cache at it.",
	}
}

func railsLang(t connTarget) connLang {
	auth, user := t.Auth, t.User != ""
	opts := func(indent string) []string {
		return []string{
			codeIf(user, indent+`username: "`+t.User+`",`),
			codeIf(auth, indent+`password: ENV["DISTCACHE_PASSWORD"],`),
		}
	}
	cfg := append([]string{
		"# inside class Application < Rails::Application",
		"config.cache_store = :redis_cache_store, {",
		`  url: "redis://` + t.Addr() + `/0",`,
	}, opts("  ")...)
	cfg = append(cfg, "}")
	extra := ""
	if user {
		extra += `, username: "` + t.User + `"`
	}
	if auth {
		extra += `, password: ENV["DISTCACHE_PASSWORD"]`
	}
	return connLang{
		ID: "rails", Name: "Rails", Group: "Frameworks", Library: "redis-rb, Rails 8 Redis cache store", Example: exampleBase + "examples/rails",
		Blocks: []connBlock{
			{Title: "Install the client", Code: "bundle add redis"},
			{Title: "Point it at this server", File: "config/application.rb", Code: codeLines(cfg...)},
			{Title: "Write a key, read it back", Code: codeLines(
				`Rails.cache.write("greeting", "hello", expires_in: 10.seconds)`,
				`Rails.cache.read("greeting")`,
			)},
		},
		Cluster: &connBlock{Title: "Cluster configuration (bundle add redis-clustering)", File: "config/application.rb", Code: codeLines(
			"config.cache_store = :redis_cache_store, {",
			`  redis: -> { Redis::Cluster.new(nodes: ["redis://`+t.Addr()+`"]`+extra+") }",
			"}",
		)},
		ClusterNote: "The Redis cache store takes a ready-made client through its redis: option.",
	}
}

func aspnetLang(t connTarget) connLang {
	code := append([]string{
		"using Microsoft.Extensions.Caching.Distributed;",
		"using StackExchange.Redis;",
		"",
		"var builder = WebApplication.CreateBuilder(args);",
	}, seOptions(t, `builder.Configuration["DISTCACHE_ADDR"]!`, `builder.Configuration["DISTCACHE_PASSWORD"]`)...)
	code = append(code,
		"var mux = await ConnectionMultiplexer.ConnectAsync(options);",
		"builder.Services.AddSingleton<IConnectionMultiplexer>(mux);",
		"builder.Services.AddStackExchangeRedisCache(o =>",
		"    o.ConnectionMultiplexerFactory = () => Task.FromResult<IConnectionMultiplexer>(mux));",
		"",
		"var app = builder.Build();",
		`app.MapGet("/greeting", async (IDistributedCache cache) =>`,
		"{",
		`    await cache.SetStringAsync("greeting", "hello", new DistributedCacheEntryOptions`,
		"        { AbsoluteExpirationRelativeToNow = TimeSpan.FromSeconds(10) });",
		`    return await cache.GetStringAsync("greeting");`,
		"});",
		"app.Run();",
	)
	return connLang{
		ID: "aspnet-core", Name: "ASP.NET Core", Group: "Frameworks", Library: "StackExchange.Redis, IDistributedCache (.NET 10)", Example: exampleBase + "examples/aspnet-core",
		Blocks: []connBlock{
			{Title: "Install the cache package", Code: "dotnet add package Microsoft.Extensions.Caching.StackExchangeRedis"},
			{Title: "Point it at this server", File: "appsettings.json", Code: codeLines(
				"{",
				`  "DISTCACHE_ADDR": "`+t.Addr()+`"`,
				"}",
			)},
			{Title: "Connect, write a key, read it back", File: "Program.cs", Code: codeLines(code...)},
		},
		ClusterNote: seClusterNote,
	}
}

func cliLang(t connTarget) connLang {
	auth := t.Auth
	conn := "-h " + t.Host + " -p " + t.PortText()
	if t.User != "" {
		conn += " --user " + t.User
	}
	return connLang{
		ID: "cli", Name: "distcache-cli / redis-cli", Group: "Tools", Library: "distcache-cli (redis-cli 8.4 compatible)",
		Example: "https://github.com/rabbicse/distcache/blob/master/docs/guides/04-cli.md",
		Blocks: []connBlock{
			{Title: "Install distcache-cli", Code: "go install github.com/rabbicse/distcache/src/cmd/distcache-cli@latest"},
			{Title: "Connect, write a key, read it back", Code: codeLines(
				codeIf(auth, `export REDISCLI_AUTH="$DISTCACHE_PASSWORD"   # both CLIs read it`),
				"distcache-cli "+conn+" SET greeting hello EX 10",
				"distcache-cli "+conn+" GET greeting",
				"distcache-cli "+conn+"   # interactive; redis-cli takes the same options",
			)},
		},
		Cluster: &connBlock{Title: "Cluster mode", Code: codeLines(
			codeIf(auth, `export REDISCLI_AUTH="$DISTCACHE_PASSWORD"`),
			"distcache-cli -c "+conn+" SET greeting hello",
		)},
		ClusterNote: "With -c the CLI follows MOVED and ASK redirections to the node that owns the key.",
	}
}

func dockerLang(t connTarget) connLang {
	return connLang{
		ID: "docker", Name: "Docker", Group: "Tools", Library: "ghcr.io/rabbicse/distcache",
		Example: "https://github.com/rabbicse/distcache/tree/master/deploy/docker",
		Blocks: []connBlock{
			{Title: "Run a server in a container", Code: codeLines(
				"# -e passes DISTCACHE_PASSWORD from your shell; without it the",
				"# container makes a password and prints it once (docker logs distcache).",
				"docker run -d --name distcache \\",
				"  -p 127.0.0.1:"+t.PortText()+":7390 \\",
				"  -v distcache-data:/data \\",
				"  -e DISTCACHE_PASSWORD \\",
				"  ghcr.io/rabbicse/distcache:latest",
			)},
			{Title: "Check that it answers", Code: codeLines(
				`export REDISCLI_AUTH="$DISTCACHE_PASSWORD"`,
				"redis-cli -p "+t.PortText()+" PING",
			)},
		},
	}
}
