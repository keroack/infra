use __PACKAGE_NAME__::greeting;

fn main() {
    // build.rs gives the binary its version: MAJOR.MINOR.PATCH+<oid>[.dirty].
    if std::env::args().nth(1).as_deref() == Some("--version") {
        println!("{}", env!("PROJECT_VERSION"));
        return;
    }
    println!("{}", greeting("__PROJECT_TITLE__"));
}
