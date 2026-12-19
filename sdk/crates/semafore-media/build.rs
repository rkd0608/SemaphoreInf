//! Builds the libvpx shim when the `vp8` feature is on.
//!
//! libvpx (BSD-3-Clause) is linked from the system: `LIBVPX_INCLUDE_DIR`/`LIBVPX_LIB_DIR` when
//! set, else pkg-config's `vpx`, else Homebrew or /usr/local; otherwise the build fails with an
//! install hint.
//! `LIBVPX_STATIC=1` links `libvpx.a` instead of the shared library.

fn main() {
    println!("cargo:rerun-if-changed=build.rs");
    println!("cargo:rerun-if-changed=csrc/vp8_shim.c");
    for var in ["LIBVPX_INCLUDE_DIR", "LIBVPX_LIB_DIR", "LIBVPX_STATIC"] {
        println!("cargo:rerun-if-env-changed={var}");
    }
    if std::env::var_os("CARGO_FEATURE_VP8").is_none() {
        return;
    }
    let (include, lib) = locate();
    let mut build = cc::Build::new();
    build.file("csrc/vp8_shim.c").warnings(true).opt_level(2);
    for dir in &include {
        build.include(dir);
    }
    build.compile("semafore_vp8_shim");
    for dir in &lib {
        println!("cargo:rustc-link-search=native={dir}");
    }
    let kind = if std::env::var("LIBVPX_STATIC").is_ok_and(|v| v == "1") {
        "static"
    } else {
        "dylib"
    };
    println!("cargo:rustc-link-lib={kind}=vpx");
}

const INSTALL_HINT: &str = "libvpx not found: the `vp8` feature of semafore-media (enabled by \
     semafore-server's `video` feature and by --all-features) needs the libvpx headers and library. \
     Install them with `brew install libvpx` (macOS) or `apt-get install libvpx-dev pkg-config` \
     (Debian/Ubuntu), or set LIBVPX_INCLUDE_DIR and LIBVPX_LIB_DIR.";

/// Include and library directories for libvpx. Panics with an install hint when none is found,
/// rather than leaving the compiler to fail on a missing `vpx/vp8cx.h`.
fn locate() -> (Vec<String>, Vec<String>) {
    let include = std::env::var("LIBVPX_INCLUDE_DIR").ok();
    let lib = std::env::var("LIBVPX_LIB_DIR").ok();
    if include.is_some() || lib.is_some() {
        let (Some(include), Some(lib)) = (include, lib) else {
            panic!("set both LIBVPX_INCLUDE_DIR and LIBVPX_LIB_DIR, or neither");
        };
        if !std::path::Path::new(&format!("{include}/vpx/vp8cx.h")).exists() {
            panic!("LIBVPX_INCLUDE_DIR={include} has no vpx/vp8cx.h. {INSTALL_HINT}");
        }
        return (vec![include], vec![lib]);
    }
    if let Ok(found) = pkg_config::Config::new().cargo_metadata(false).probe("vpx") {
        let paths = |v: &[std::path::PathBuf]| v.iter().map(|p| p.display().to_string()).collect();
        return (paths(&found.include_paths), paths(&found.link_paths));
    }
    for prefix in ["/opt/homebrew", "/usr/local"] {
        if std::path::Path::new(&format!("{prefix}/include/vpx/vp8cx.h")).exists() {
            return (
                vec![format!("{prefix}/include")],
                vec![format!("{prefix}/lib")],
            );
        }
    }
    panic!("{INSTALL_HINT}");
}
