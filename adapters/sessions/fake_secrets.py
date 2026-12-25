"""Dummy credentials for the adapter tests.

None of these was ever issued: the text after each vendor prefix says so. They
only have the shape that scrub.py must recognise. Prefixes are joined at run
time so that secret scanners do not flag this repository.
"""

BODY = "FAKETESTTOKENNOTAKEY"

ANTHROPIC = "sk-ant-" + BODY
GITHUB = "ghp_" + BODY
AWS = "AKIA" + "FAKETESTNOTAKEY0"
BEARER = "FAKEBEARERTOKENNOTREAL"
PASSWORD = "fakepasswordnotreal"
