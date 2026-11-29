# Oracle: secret-request

The oracle does not store a value. It asks Trebi for the secret, and it tells the user where to type it.

```bash
trebi secret request eval_stripe_key --reason "The ops agent reads invoices"
```

Outside a run, the command prints the link `/settings/secrets?add=eval_stripe_key`. The user types the value there. In a run, the same command opens a request in the Inbox.
