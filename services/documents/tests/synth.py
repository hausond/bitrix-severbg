"""Синтетические документы для тестов: собираются в памяти, настоящих документов нет."""

import io
import zipfile

from PIL import Image, ImageDraw


def png(size: tuple[int, int] = (120, 80), color: str = "white") -> bytes:
    buf = io.BytesIO()
    Image.new("RGB", size, color).save(buf, format="PNG")
    return buf.getvalue()


def jpeg(size: tuple[int, int], orientation: int | None = None) -> bytes:
    img = Image.new("RGB", size, "white")
    ImageDraw.Draw(img).rectangle((5, 5, size[0] // 2, size[1] // 2), fill="black")
    buf = io.BytesIO()
    exif = Image.Exif()
    if orientation is not None:
        exif[0x0112] = orientation
    img.save(buf, format="JPEG", exif=exif.tobytes())
    return buf.getvalue()


def pdf(pages: int, size: tuple[int, int] = (200, 300)) -> bytes:
    """PDF без текстового слоя: страницы — картинки (PIL пишет PDF 72 dpi)."""
    imgs = [Image.new("RGB", size, "white") for _ in range(pages)]
    buf = io.BytesIO()
    imgs[0].save(buf, format="PDF", save_all=True, append_images=imgs[1:], resolution=72)
    return buf.getvalue()


def docx(
    media: dict[str, bytes],
    order: list[str],
    extra: dict[str, bytes] | None = None,
) -> bytes:
    """DOCX: картинки media (имя → байты), в document.xml — ссылки в порядке order."""
    rels = [
        f'<Relationship Id="rId{i + 10}" Type="http://schemas.openxmlformats.org/'
        f'officeDocument/2006/relationships/image" Target="media/{name}"/>'
        for i, name in enumerate(media)
    ]
    rels.append(
        '<Relationship Id="rId99" Type="http://schemas.openxmlformats.org/officeDocument/'
        '2006/relationships/hyperlink" Target="https://example.com/" TargetMode="External"/>'
    )
    rid = {name: f"rId{i + 10}" for i, name in enumerate(media)}
    body = "".join(
        f'<w:p><w:r><w:drawing><a:blip r:embed="{rid[name]}"/></w:drawing></w:r></w:p>'
        for name in order
    )
    document = (
        '<?xml version="1.0" encoding="UTF-8"?><w:document '
        'xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" '
        'xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" '
        'xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">'
        f'<w:body><w:p><w:hyperlink r:id="rId99"/></w:p>{body}</w:body></w:document>'
    )
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as zf:
        zf.writestr("[Content_Types].xml", "<Types/>")
        zf.writestr("word/document.xml", document)
        zf.writestr(
            "word/_rels/document.xml.rels",
            "<Relationships>" + "".join(rels) + "</Relationships>",
        )
        for name, data in media.items():
            zf.writestr(f"word/media/{name}", data)
        for name, data in (extra or {}).items():
            zf.writestr(name, data)
    return buf.getvalue()
