use __PACKAGE_NAME__::greeting;

#[test]
fn the_crate_greets_from_outside() {
    assert_eq!(greeting("x"), "Hello from x.");
}
