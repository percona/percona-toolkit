DROP DATABASE IF EXISTS test;
CREATE DATABASE test;

USE test;

CREATE TABLE `min_chunk` (
  `id` int(11) NOT NULL AUTO_INCREMENT,
  `s` varchar(64) DEFAULT NULL,
  `g` int(11) NOT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=latin1;

-- 8192 rows
INSERT INTO min_chunk VALUES (NULL, uuid(), FLOOR(1 + RAND() * 60));
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;
INSERT INTO min_chunk SELECT NULL, uuid(), FLOOR(1 + RAND() * 60) FROM min_chunk;

ANALYZE TABLE min_chunk;
