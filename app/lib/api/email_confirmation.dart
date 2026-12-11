// The email confirmation link of docs/api.md: the page the mail links to,
// with the link's token in its fragment.
library;

/// The path of the page a confirmation email links to.
const emailConfirmationPath = '/confirm-email';

/// emailLinkToken reads the token of a confirmation link from the address the
/// web app was opened at: the fragment of its page, which no server log or
/// Referer header holds. It returns null for any other page, and an empty
/// string for the page without a token.
String? emailLinkToken(Uri page) =>
    page.path == emailConfirmationPath ? page.fragment : null;
