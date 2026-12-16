//! Talk to DistCache's protobuf port with typed requests.
//!
//! Set with a time to live, Get, Ttl, Incr, MGet and Delete, then one command
//! sent as args. Connects to 127.0.0.1:6390, or to DISTCACHE_PB_ADDR
//! (host:port), and sends AUTH first when DISTCACHE_PASSWORD is set. The messages are generated from proto/distcache.proto by
//! build.rs at build time.

use std::io::{BufReader, Read, Write};
use std::net::TcpStream;

use prost::Message;

/// Generated from proto/distcache.proto (package distcache.v1).
mod pb {
    include!(concat!(env!("OUT_DIR"), "/distcache.v1.rs"));
}

use pb::{reply::Value, request::Op};

type Res<T> = Result<T, Box<dyn std::error::Error>>;

/// Reads a protobuf varint, one byte at a time.
fn read_varint(r: &mut impl Read) -> Res<u64> {
    let (mut value, mut shift) = (0u64, 0u32);
    loop {
        let mut b = [0u8; 1];
        r.read_exact(&mut b)?;
        value |= u64::from(b[0] & 0x7F) << shift;
        if b[0] < 0x80 {
            return Ok(value);
        }
        shift += 7;
        if shift > 63 {
            return Err("varint too long".into());
        }
    }
}

/// Reads one length-prefixed Reply.
fn read_reply(r: &mut impl Read) -> Res<pb::Reply> {
    let len = read_varint(r)? as usize;
    let mut buf = vec![0u8; len];
    r.read_exact(&mut buf)?;
    Ok(pb::Reply::decode(buf.as_slice())?)
}

/// Sends one length-prefixed Request at a time and reads its Reply.
struct Client {
    sock: TcpStream,
    reader: BufReader<TcpStream>,
}

impl Client {
    fn connect(addr: &str) -> Res<Client> {
        let sock = TcpStream::connect(addr)?;
        let reader = BufReader::new(sock.try_clone()?);
        Ok(Client { sock, reader })
    }

    /// Sends op and returns its reply. An error reply
    /// is returned as an Err.
    fn call(&mut self, op: Op) -> Res<pb::Reply> {
        let req = pb::Request { args: vec![], op: Some(op) };
        self.send(&req)
    }

    /// Sends one command as args, the words of any command.
    fn call_args(&mut self, name: &str, args: &[&[u8]]) -> Res<pb::Reply> {
        let req = pb::Request { args: args.iter().map(|a| a.to_vec()).collect(), op: None };
        let reply = self.send(&req)?;
        println!("{name:30} {}", show(&reply));
        Ok(reply)
    }

    fn send(&mut self, req: &pb::Request) -> Res<pb::Reply> {
        self.sock.write_all(&req.encode_length_delimited_to_vec())?;
        let reply = read_reply(&mut self.reader)?;
        if let Some(Value::Error(e)) = &reply.value {
            return Err(String::from_utf8_lossy(e).into_owned().into());
        }
        Ok(reply)
    }
}

/// Renders a reply for printing.
fn show(r: &pb::Reply) -> String {
    match &r.value {
        Some(Value::SimpleString(s)) => String::from_utf8_lossy(s).into_owned(),
        Some(Value::BulkString(s)) => format!("{:?}", String::from_utf8_lossy(s)),
        Some(Value::Integer(n)) => n.to_string(),
        Some(Value::Null(_)) => "(nil)".to_string(),
        Some(Value::Array(a)) => {
            let items: Vec<String> = a.items.iter().map(show).collect();
            format!("[{}]", items.join(", "))
        }
        other => format!("{other:?}"),
    }
}

fn run() -> Res<()> {
    let addr = std::env::var("DISTCACHE_PB_ADDR").unwrap_or_else(|_| "127.0.0.1:6390".into());
    let mut c = Client::connect(&addr)?;
    if let Some(password) = std::env::var("DISTCACHE_PASSWORD").ok().filter(|p| !p.is_empty()) {
        let auth = pb::Request { args: vec![b"AUTH".to_vec(), password.into_bytes()], op: None };
        c.send(&auth).map_err(|e| format!("AUTH failed: {e}"))?;
    }

    // Each step prints "<name> <reply>"; a failed step returns its error.
    let steps: Vec<(&str, Op)> = vec![
        (
            "Set greeting (60 s)",
            Op::Set(pb::Set {
                key: b"greeting".to_vec(),
                value: b"hello".to_vec(),
                ttl_ms: 60_000,
                ..Default::default()
            }),
        ),
        ("Get greeting", Op::Get(pb::Get { key: b"greeting".to_vec() })),
        ("Ttl greeting", Op::Ttl(pb::Ttl { key: b"greeting".to_vec() })),
        ("Incr visits", Op::Incr(pb::Incr { key: b"visits".to_vec() })),
        (
            "MGet greeting visits missing",
            Op::Mget(pb::MGet {
                keys: vec![b"greeting".to_vec(), b"visits".to_vec(), b"missing".to_vec()],
            }),
        ),
        (
            "Delete greeting visits",
            Op::Delete(pb::Del { keys: vec![b"greeting".to_vec(), b"visits".to_vec()] }),
        ),
    ];
    for (name, op) in steps {
        let reply = c.call(op).map_err(|e| format!("{name}: {e}"))?;
        println!("{name:30} {}", show(&reply));
    }
    // Any other command goes in args.
    c.call_args("args: PING", &[b"PING"])?;
    Ok(())
}

fn main() {
    if let Err(e) = run() {
        eprintln!("{e}");
        std::process::exit(1);
    }
}
