"""Run against a local CPA v8 executable and this project's built plugin."""
import argparse
import json
from pathlib import Path
import socket
import subprocess
import tempfile
import time
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qs, urlencode, urlsplit
from urllib.request import Request, urlopen


def check(host, plugins):
    with tempfile.TemporaryDirectory() as temp:
        root = Path(temp)
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        config = {
            "server": {"host": "127.0.0.1", "port": port},
            "management": {"secret-key": "local-fixture-key", "disable-control-panel": True},
            "plugins": {"enabled": True, "dir": str(plugins), "configs": {"commandcode": {"enabled": True}}},
            "oauth": {"auth-dir": str(root / "auth")},
        }
        path = root / "config.yaml"
        path.write_text(json.dumps(config), encoding="utf8")

        def management(route):
            req = Request(f"http://127.0.0.1:{port}/v8/management/oauth/{route}",
                          headers={"Authorization": "Bearer local-fixture-key"})
            with urlopen(req, timeout=4) as res:
                return json.load(res)

        with (root / "server.log").open("w") as log:
            proc = subprocess.Popen([host, "-local-model", "-config", str(path)], cwd=root, stdout=log, stderr=log)
            try:
                for _ in range(100):
                    if proc.poll() is not None:
                        raise RuntimeError("CPA exited before login")
                    try:
                        login = management("auth-url?provider=commandcode")
                        break
                    except HTTPError:
                        raise
                    except URLError:
                        time.sleep(.15)
                else:
                    raise RuntimeError("CPA did not start")
                query = parse_qs(urlsplit(login["url"]).query)
                state = query["state"][0]
                callback = query["callback"][0]
                fields = dict(apiKey="fixture-key", userId="fixture-id", userName="Fixture", keyName="test")
                def submit(value):
                    req = Request(callback, data=urlencode(dict(fields, state=value)).encode(),
                                  headers={"Origin": "https://commandcode.ai"})
                    return urlopen(req, timeout=4)
                try:
                    submit("incorrect")
                except HTTPError as exc:
                    assert exc.code == 403
                else:
                    raise AssertionError("wrong state accepted")
                with submit(state) as res:
                    assert b"Copy this page URL" in res.read()
                    redirect = res.url
                assert management("status?" + urlencode({"state": login["state"]}))["status"] == "wait"
                req = Request(f"http://127.0.0.1:{port}/v8/management/oauth/callback",
                              data=json.dumps({"provider": "commandcode", "redirect_url": redirect}).encode(),
                              headers={"Content-Type": "application/json"})
                with urlopen(req, timeout=4) as res:
                    assert json.load(res)["status"] == "ok"
                for _ in range(80):
                    status = management("status?" + urlencode({"state": login["state"]}))
                    if status["status"] != "wait":
                        break
                    time.sleep(.25)
                assert status["status"] == "ok", status
                records = list((root / "auth").glob("commandcode-*.json"))
                assert len(records) == 1
                record = json.loads(records[0].read_text())
                assert record["type"] == "commandcode"
                assert all(record[k] == v for k, v in fields.items())
            except Exception:
                log.flush()
                print((root / "server.log").read_text(errors="replace")[-3500:])
                raise
            finally:
                proc.terminate()
                proc.wait(timeout=10)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("host", type=Path)
    parser.add_argument("--plugins", type=Path, default=Path("plugins"))
    args = parser.parse_args()
    check(args.host.resolve(), args.plugins.resolve())
    print("CPA loaded the plugin and saved the fixture credential.")
