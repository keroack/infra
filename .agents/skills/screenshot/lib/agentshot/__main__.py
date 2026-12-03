# Native gap: Python's module runner does not infer the screenshot CLI's main function.
import sys

from .cli import main

sys.exit(main())
