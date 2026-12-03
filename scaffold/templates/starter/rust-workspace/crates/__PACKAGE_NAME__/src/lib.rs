//! The starter's one message.

/// Greets `name`.
pub fn greeting(name: &str) -> String {
    format!("Hello from {name}.")
}

#[cfg(test)]
mod tests {
    use super::greeting;

    #[test]
    fn greets_its_subject() {
        assert_eq!(greeting("demo"), "Hello from demo.");
    }
}
