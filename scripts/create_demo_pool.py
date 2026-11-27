"""生成可重复的原创抽象图片，供本地图片池演示与集成测试使用。"""

from pathlib import Path
import hashlib
import json
import math

from PIL import Image, ImageDraw


def create_image(index: int, destination: Path) -> dict:
    palettes = [
        ((244, 219, 172), (104, 143, 146), (181, 92, 70)),
        ((237, 224, 197), (76, 105, 97), (200, 159, 88)),
        ((226, 208, 215), (101, 113, 157), (220, 151, 120)),
    ]
    paper, dark, accent = palettes[index]
    size = 960
    image = Image.new("RGB", (size, size), paper)
    pixels = image.load()
    for y in range(size):
        for x in range(size):
            # 固定公式保留可复现性，内容仅由色彩与几何图形组成。
            weight = 0.18 * y / size + 0.035 * math.sin(x / 140 + index)
            pixels[x, y] = tuple(round(a * (1 - weight) + b * weight) for a, b in zip(paper, dark))
    drawing = ImageDraw.Draw(image)
    drawing.ellipse((150, 110, 780, 740), fill=dark)
    drawing.ellipse((330, 170, 730, 570), fill=paper)
    drawing.ellipse((410, 210, 660, 460), fill=accent)
    for step in range(9):
        y = 540 + step * 29
        drawing.arc((70 - step * 15, y - 90, 880 + step * 12, y + 180), 180, 355, fill=paper, width=8)
    drawing.rectangle((110, 815, 850, 819), fill=accent)
    image.save(destination, optimize=True)
    return {
        "filename": destination.name,
        "sha256": hashlib.sha256(destination.read_bytes()).hexdigest(),
        "width": size,
        "height": size,
        "source": "ORIGINAL_PROCEDURAL_ART",
        "review": "纯抽象色彩和几何图形；导入生产图库时由管理员确认检查记录。",
    }


def main() -> None:
    root = Path(__file__).resolve().parents[1]
    destination = root / "fixtures" / "fallback"
    destination.mkdir(parents=True, exist_ok=True)
    images = [create_image(index, destination / f"salon-{index + 1}.png") for index in range(3)]
    (destination / "manifest.json").write_text(
        json.dumps({"title": "缪斯与算法 · 抽象色彩练习", "images": images}, ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
    )


if __name__ == "__main__":
    main()
