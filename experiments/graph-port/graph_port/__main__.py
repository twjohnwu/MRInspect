"""python -m graph_port：先清環境變數，才載入其他東西。"""

import sys

from graph_port import environment

api_key = environment.take_key()

from graph_port import cli  # noqa: E402

sys.exit(cli.main(sys.argv[1:], api_key))
