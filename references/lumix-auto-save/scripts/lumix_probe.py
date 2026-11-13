#!/usr/bin/env python3
"""探测并建立 LUMIX Wi-Fi API 会话（不执行拍摄、切换模式或下载）。"""

from __future__ import annotations

import argparse
import json
import secrets
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import xml.etree.ElementTree as ET


CLIENT_ID_PREFIX = "4D454930-0100-1000-8001-"
STATE_FILE = ".lumix/pairing.json"
LUMIX_HEADERS = {"User-Agent": "LUMIX Sync"}


def get(url: str, *, headers: dict[str, str] | None = None) -> tuple[int, str]:
    request = urllib.request.Request(url, headers={**LUMIX_HEADERS, **(headers or {})})
    try:
        with urllib.request.urlopen(request, timeout=6) as response:
            return response.status, response.read().decode("utf-8", errors="replace")
    except urllib.error.HTTPError as error:
        return error.code, error.read().decode("utf-8", errors="replace")


def camera_url(ip: str, **params: str) -> str:
    return f"http://{ip}/cam.cgi?{urllib.parse.urlencode(params)}"


def device_info(ip: str) -> tuple[str, dict[str, str]]:
    status, body = get(f"http://{ip}:60606/Lumix/Server0/ddd")
    if status != 200:
        raise RuntimeError(f"读取相机设备描述失败：HTTP {status}")

    root = ET.fromstring(body)
    device = next(element for element in root.iter() if element.tag.endswith("device"))
    values = {
        element.tag.rsplit("}", 1)[-1]: (element.text or "")
        for element in device.iter()
    }
    udn = values.get("UDN", "")
    if not udn.startswith("uuid:"):
        raise RuntimeError("相机设备描述中缺少 UDN")
    return udn.removeprefix("uuid:"), values


def encode_pairing_value(value: str, key: int) -> str:
    """复现 LUMIX Sync 的新版 req_acc_e 参数变换。"""
    padded = value
    while len(padded) % 4:
        padded += "\xff"

    result: list[str] = []
    for offset in range(0, len(padded), 4):
        chunk = padded[offset : offset + 4]
        word = (
            (ord(chunk[0]) << 24)
            | (ord(chunk[1]) << 16)
            | (ord(chunk[2]) << 8)
            | ord(chunk[3])
        )
        transformed = (word ^ key) & 0xFFFFFFFF
        swapped = int.from_bytes(transformed.to_bytes(4, "big"), "little")
        result.append(f"{swapped:08x}")
    return "".join(result)


def client_id(seed: str | None) -> str:
    if seed is None:
        seed = secrets.token_hex(6).upper()
    if len(seed) != 12 or any(char not in "0123456789abcdefABCDEF" for char in seed):
        raise RuntimeError("客户端种子必须是 12 位十六进制字符")
    return CLIENT_ID_PREFIX + seed.upper()


def begin_pairing(ip: str, name: str, client_uuid: str) -> tuple[str, int]:
    status, response = get(camera_url(ip, mode="accctrl", type="req_acc_g"))
    if status != 200:
        raise RuntimeError(f"启动连接协商失败：HTTP {status}")
    fields = response.strip().split(",")
    if len(fields) < 2 or fields[0] != "ok":
        raise RuntimeError(f"相机未返回认证密钥：{response.strip()}")
    try:
        key = int(fields[1].strip(), 16)
    except ValueError as error:
        raise RuntimeError(f"认证密钥格式异常：{fields[1]!r}") from error

    status, response = get(
        camera_url(
            ip,
            mode="accctrl",
            type="req_acc_e",
            value=encode_pairing_value(client_uuid, key),
            value2=encode_pairing_value(name, key),
        )
    )
    if status != 200:
        raise RuntimeError(f"发送配对请求失败：HTTP {status}")
    return response.strip(), key


def load_state() -> dict[str, object]:
    try:
        with open(STATE_FILE, encoding="utf-8") as file:
            return json.load(file)
    except FileNotFoundError as error:
        raise RuntimeError("未找到待确认的配对状态；请先运行 --begin-pairing") from error


def save_state(state: dict[str, object]) -> None:
    from pathlib import Path

    path = Path(STATE_FILE)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(state), encoding="utf-8")


def finish_pairing() -> str:
    state = load_state()
    ip = str(state["ip"])
    name = str(state["name"])
    client_uuid = str(state["client_uuid"])
    key = int(state["key"])
    status, response = get(
        camera_url(
            ip,
            mode="accctrl",
            type="req_acc_e",
            value=encode_pairing_value(client_uuid, key),
            value2=encode_pairing_value(name, key),
        )
    )
    if status != 200:
        raise RuntimeError(f"完成配对失败：HTTP {status}")
    fields = response.strip().split(",")
    if fields[0] != "ok" or len(fields) < 2:
        raise RuntimeError(f"相机尚未确认配对：{response.strip()}")
    return fields[-1]


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ip", default="10.0.0.140", help="相机 IPv4 地址")
    parser.add_argument("--begin-pairing", action="store_true", help="发出配对请求后停止，等待相机确认")
    parser.add_argument("--finish-pairing", action="store_true", help="在相机确认后完成配对")
    parser.add_argument("--name", default="lumix-autosave", help="向相机声明的客户端名称")
    parser.add_argument("--client-seed", help="固定客户端 ID 的 12 位十六进制种子")
    parser.add_argument(
        "--max-pairing-attempts",
        type=int,
        default=30,
        help="等待相机生成确认消息的最大轮询次数（默认 30）",
    )
    args = parser.parse_args()

    udn, info = device_info(args.ip)
    print(f"相机：{info.get('friendlyName', '未知')}")
    print(f"型号：{info.get('modelName', '未知')}")
    print(f"固件：{info.get('X_FirmVersion', '未知')}")
    print(f"UDN：{udn}")

    if not args.begin_pairing and not args.finish_pairing:
        return 0

    if args.begin_pairing and args.finish_pairing:
        raise RuntimeError("--begin-pairing 与 --finish-pairing 只能二选一")
    if args.begin_pairing:
        identifier = client_id(args.client_seed)
        if args.max_pairing_attempts < 1:
            raise RuntimeError("最大轮询次数必须至少为 1")
        print(f"客户端 ID：{identifier}")
        for attempt in range(1, args.max_pairing_attempts + 1):
            response, key = begin_pairing(args.ip, args.name, identifier)
            save_state({"ip": args.ip, "name": args.name, "client_uuid": identifier, "key": key})
            print(f"第 {attempt} 次配对响应：{response}")
            if response.startswith("ok,"):
                session = response.split(",")[-1]
                status, body = get(
                    camera_url(args.ip, mode="getstate"),
                    headers={"X-SESSION_ID": session},
                )
                if status != 200:
                    raise RuntimeError(f"认证后状态读取失败：HTTP {status}")
                print(f"会话已建立；认证后状态：{body.strip()}")
                return 0
            if response.startswith("ok_under_research,"):
                print("相机已生成确认消息；已停止请求。请在相机上确认后运行 --finish-pairing。")
                return 0
            if not response.startswith("ok_under_research_no_msg,"):
                raise RuntimeError(f"相机返回了非预期配对响应：{response}")
            time.sleep(1)
        raise RuntimeError("相机在限定时间内没有生成确认消息")

    session = finish_pairing()
    headers = {"X-SESSION_ID": session}
    status, body = get(camera_url(args.ip, mode="getstate"), headers=headers)
    if status != 200:
        raise RuntimeError(f"读取认证后状态失败：HTTP {status}")
    print(f"会话已建立；认证后状态：{body.strip()}")
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except (OSError, RuntimeError, ET.ParseError) as error:
        print(f"失败：{error}", file=sys.stderr)
        raise SystemExit(1)
