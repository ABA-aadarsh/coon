import { ERROR_MESSAGES, Layout } from "../layout";

/**
 * Login failure page (plans/11-admin-ui.md, plans/04-auth.md): shown for
 * `/admin/login?error=<code>` after a failed web OAuth round. Only a mapped
 * sentence and the retry link appear — never a stack, never echoed input.
 */

export type TLoginProps = {
  readonly error: string;
};

export function LoginPage(props: TLoginProps) {
  const message = ERROR_MESSAGES[props.error] ?? "login failed";

  return (
    <Layout title="log in">
      <h1>Log in</h1>
      <p class="flash error">{message}</p>
      <p>
        <a href="/admin/login">try again</a>
      </p>
    </Layout>
  );
}
