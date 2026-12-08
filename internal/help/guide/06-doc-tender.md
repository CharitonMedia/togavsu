# Doc Tender

## Doc Tender {#doc-tender}
<!-- template: doctender/review.html, doctender/guide.html, doctender/admin.html | path: /doc-tender/review, /doc-tender/guide, /admin/doc-tender | where: Sidebar > Documents > Doc Tender (admins and attorneys) | keywords: review queue, file processing, naming, categories, markdown copy, exceptions, ocr, transcript -->
Doc Tender reads every file as soon as it lands in a matter. That covers staff and client uploads, saves from the editor, importers, the drop folder, and files from modules. With the email module or a phone or Zoom module installed, filed mail and recordings come in the same way.

It reads nothing while an admin has **Doc Tender On** switched off under Administrative > Doc Tender. A file on a closed matter shows **Not processed (matter closed)** and costs nothing until the matter reopens. Until the AI tab has a provider key, files are stored and listed while their jobs wait. A key for any provider except the local model starts it. Labeling and categorizing never run on a local model.

### How each file type is read and checked
- Text files, Markdown and HTML included, are read as they are.
- Word-type documents (DOCX, DOC, ODT, RTF) are converted, then checked against the word and page counts saved inside the document. A document with no saved counts fails the check, and it goes to review after its retries: six tries over about 38 hours by default.
- Spreadsheets (XLSX and CSV) become one table per sheet, checked by row and column counts.
- PDFs are read one page at a time. A page with a text layer is checked against an OCR read of that page; a scanned page is checked against a second read by Tesseract. A failed page is retried by itself.
- Photos are read and described. Once a matter goes 10 minutes with no new photos (the default), photos of one multi-page document are combined into one PDF, a photo to a page, and the photos stay linked to it as its sources.
- Audio gets a transcript with speakers and timestamps, checked for gaps. Video adds what's on screen, one frame a second by default, on the same timeline.
- Anything else is flagged as unsupported and stays in the matter.

Every file it reads gets a Markdown copy saved next to the original, with the same name and the .md extension. Search and modules read that copy. A reprocess adds a new copy and keeps the old one. The copies are deleted only when an admin empties the file from the trash.

Doc Tender labels each file with what it is, its date, and a summary. The label also pulls the key names, dates, amounts, and case numbers, each tied to its page or timestamp. Each file gets one category and moves into that category's folder. Choosing a category sets no deadline and sends nothing.

### Doc Tender names a file once
Names come from the naming pattern. The default is client last name, matter number, what the file is, and the document's own date, in lowercase with hyphens: smith-2026-0042-motion-to-withdraw-2026-10-15.docx. A document with no date gets no date in its name. If the matter already has that name, Doc Tender adds -2, then -3. Status never goes in a name.

Once a person sets a file's name, category, matter, or photo grouping, that value is locked against Doc Tender.

### Only exceptions reach the review queue
A file goes to the queue when:
- Doc Tender's confidence in part of the name, or in the category, is below 0.90 (the default).
- A check model disagrees with its answer.
- It can't match the file to a matter, or the file looks like it belongs to a different one.
- Reading the file still failed after its retries.
- The file is password-protected or damaged.
- The file is a type Doc Tender can't read.
- The file holds text written to give orders to an AI model. Doc Tender leaves the file's name and folder alone and emails the admins right away.
- The AI provider has been down for an hour (the default).

Admins and attorneys see the queue. The Doc Tender entry in the sidebar shows a live count of the open items you can see. Every file in the queue stays listed with its flag, and you can still open it and download it.

To clear an item, click **Review**, pick one of these, and click **Save decision**:
- **Accept** takes the best answer.
- **Correct** lets you set the right name or category, or regroup photos.
- **Assign matter** puts the file on the matter whose id you type. A matter's id is the last part of its page address, after /practice/matters/.
- **Retry** runs the failed step again.
- **Keep as is** leaves the file the way it is, flag and all.

Doc Tender never moves a file to another matter on its own.

### Admins set it up on two pages and the AI tab
The [Doc Tender settings](/admin/doc-tender) page (admins only) holds the naming pattern and the categories, each with its folder and tier. A high-tier category needs two models to agree. The same page shows AI spend, day by day, for each matter and file type.

[Administrative > Doc Tender](/admin?tab=doc_tender) has the **Doc Tender On** switch and sets the review confidence, how long photos wait before grouping, the retry schedule, who gets review emails, and the daily summary. Doc Tender's models are on the AI tab. The Files tab on a matter shows each file's Doc Tender status.

## Doc Tender review item {#doc-tender-item}
<!-- template: doctender/item.html | path: /doc-tender/review/{exception_id} | where: Sidebar > Documents > Doc Tender > Review | keywords: accept, correct, assign matter, retry, keep as is, best answer, prompt injection -->
One item from the review queue. It shows the file and what's wrong, plus any other flags on it. Doc Tender's best answer is below. To clear it:
1. Pick **Accept**, **Correct**, **Assign matter**, **Retry**, or **Keep as is**.
2. Add a note if you want one.
3. Click **Save decision**.

When the photo-grouping models disagree, there's no answer to accept. Choose **Correct** and enter the grouping: file ids in page order, with a semicolon between groups. The photos' ids are listed after "files" in Doc Tender's best answer on this page.

If a file holds text written to give orders to an AI model, that text is quoted on this page only. Nothing in it is followed. See [Doc Tender](/help/topics/doc-tender) for what each problem means.
