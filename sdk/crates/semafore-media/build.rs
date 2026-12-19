//! Builds the libvpx shim when the `vp8` feature is on.
//!
//! libvpx (BSD-3-Clause) is linked from the system: `LIBVPX_INCLUDE_DIR`/`LIBVPX_LIB_DIR` when
//! set, else pkg-config's `vpx`, else the usual prefixes (Homebrew, /usr/local, /usr).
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
    if let Some(dir) = &include {
        build.include(dir);
    }
    build.compile("semafore_vp8_shim");
    if let Some(dir) = &lib {
        println!("cargo:rustc-link-search=native={dir}");
    }
    let kind = if std::env::var("LIBVPX_STATIC").is_ok_and(|v| v == "1") {
        "static"
    } else {
        "dylib"
    };
    println!("cargo:rustc-link-lib={kind}=vpx");
}

/// Include and library directories for libvpx; `None` means the compiler's defaults.
fn locate() -> (Option<String>, Option<String>) {
    let include = std::env::var("LIBVPX_INCLUDE_DIR").ok();
    let lib = std::env::var("LIBVPX_LIB_DIR").ok();
    if include.is_some() || lib.is_some() {
        return (include, lib);
    }
    if let Ok(found) = pkg_config::Config::new().cargo_metadata(false).probe("vpx") {
        return (
            found.include_paths.first().map(|p| p.display().to_string()),
            found.link_paths.first().map(|p| p.display().to_string()),
        );
    }
    for prefix in ["/opt/homebrew", "/usr/local", "/usr"] {
        if std::path::Path::new(&format!("{prefix}/include/vpx/vp8cx.h")).exists() {
            return (
                Some(format!("{prefix}/include")),
                Some(format!("{prefix}/lib")),
            );
        }
    }
    (None, None)
}
