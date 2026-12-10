# Message-ID fixtures

Raw messages, with CRLF line ends, that `TestReadMail_messageID` delivers and reads back.

- `rfc5322-a1-1.eml` is the message of RFC 5322 Appendix A.1.1, "A Message from One Person to Another with Simple Addressing", copied as the RFC prints it.
- `rfc5322-a5.eml` is the message of RFC 5322 Appendix A.5, "White Space, Comments, and Other Oddities", copied as the RFC prints it. Its Message-ID follows a run of spaces.
- The other files were written for these tests. Each one shows one shape of the header that a sender can produce: `folded.eml` folds it onto a continuation line, `comment.eml` adds a comment after the id, `smuggled.eml` adds text that looks like another header, `non-ascii.eml` uses a character outside ASCII, and `missing.eml` has no Message-ID header.
