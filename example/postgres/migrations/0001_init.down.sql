ALTER TABLE "books" DROP CONSTRAINT "books_author_id_fkey";
ALTER TABLE "shelf_books" DROP CONSTRAINT "shelf_books_book_id_fkey";
ALTER TABLE "shelf_books" DROP CONSTRAINT "shelf_books_shelf_id_fkey";
DROP TABLE "authors";
DROP TABLE "books";
DROP TABLE "shelf_books";
DROP TABLE "shelves";
DROP TYPE "genre";
