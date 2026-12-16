//! Compiles proto/distcache.proto into OUT_DIR with the protoc bundled in
//! protoc-bin-vendored, so no system protoc is needed.

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let proto_dir = "../../../proto";
    let proto = "../../../proto/distcache.proto";
    let mut config = prost_build::Config::new();
    config.protoc_executable(protoc_bin_vendored::protoc_bin_path()?);
    config.compile_protos(&[proto], &[proto_dir])?;
    println!("cargo:rerun-if-changed={proto}");
    Ok(())
}
